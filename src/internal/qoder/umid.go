// umid.go Qoder 国际版的「阿里安全盾（UMID）」设备指纹。
//
// ── 为什么需要它（2.42，实测根因）──────────────────────────────────────
//
// 国际版（qoder.sh）的每日领 100 Credits 活动**只在带 UMID 风控头时才下发**：
// 缺 `Cosy-MachineToken / Cosy-MachineCode / Cosy-MachineType` 时，`/me/campaigns`
// 只返回付费推广位（VIEW_DETAILS），**没有 CLAIM_BENEFIT** —— 症状就是"国际版
// 签不到积分"，容易误判成"上游没这活动"（官方文档明写国际版所有个人用户可领）。
//
// ── 协议来源（MIT，逐字移植）───────────────────────────────────────────
//
// 参考 luode0320/cpa-workbuddy-plugin 的 qoder-ai/umid*.go（MIT），其自述
// 「纯 Go 独立实现阿里安全盾 UMID 设备指纹协议」。协议本质：
//  1. 用账号 uid+盐 派生一个虚拟硬件画像，封装成 cfcd 段 → zlib → AES-128-CBC；
//  2. POST 到 alibabachengdun repPc.json，拿回 `dt`（AES 密文）→ 解密出 `eeid`；
//  3. `eeid` 即 machineToken；再由 xxh64 派生 machineType / machineCode。
//
// ★ 与原实现的唯一差异：它用 github.com/google/uuid 生成 MachineID，这里改用
// **标准库自实现 UUIDv5（SHA-1 名字空间版）**，避免为一个字符串引入第三方依赖
// （本工程 CGO_ENABLED=0 最小依赖，原则见 go.mod 无第三方）。
package qoder

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/bits"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// epUMIDRepPC 阿里安全盾的 UMID 上报端点（逆向自官方 runtime-info 组件）。
	epUMIDRepPC = "http://us-pum.alibabachengdun.com/repPc.json?e=1000&pn=runtime-info-linux&os=8&sv=1.5.0&pv=NA&pt=1"
	// umidUserAgent 该端点期望的 UA（官方组件内置值）。
	umidUserAgent = "Mozilla/5.0 (Windows; U; Windows NT 5.1; zh-CN; rv:1.9.2.3) Gecko/20100401 Firefox/3.6.3 SG/1.0.0"
	// umidCacheTTL UMID 缓存时长（官方令牌有效期较长，12h 足够且避免频繁请求）。
	umidCacheTTL = 12 * time.Hour

	xxhPrime1 uint64 = 11400714785074694791
	xxhPrime2 uint64 = 14029467366897019727
	xxhPrime3 uint64 = 1609587929392839161
	xxhPrime4 uint64 = 9650029242287828579
	xxhPrime5 uint64 = 2870177450012600261
)

// UMIDIdentity 单个账号请求国际版业务接口所需的完整设备标识头。
type UMIDIdentity struct {
	MachineID       string
	MachineHostname string
	MachineOS       string
	MachineToken    string
	MachineType     string
	MachineCode     string
}

type umidCacheEntry struct {
	identity  UMIDIdentity
	fetchedAt time.Time
}

// umidCache uid → *umidCacheEntry（按账号隔离设备指纹：多账号 = 多台虚拟设备）。
var umidCache sync.Map

// umidAESKeys 官方内嵌的 10 组 AES-128 密钥（报文首字节指明用哪一组）。
var umidAESKeys = [10][16]byte{
	{'I', 'z', 'y', 'l', 'U', 'K', '0', 'F', '>', 'm', 'L', '8', '*', '8', 'r', '*'},
	{'u', 'j', 'q', 'h', 'o', ':', 'Z', '>', '2', '}', 'C', ')', 'i', 'R', 'F', 'U'},
	{'<', 'p', 'R', 'X', 'G', ';', '$', 'M', 's', '<', '<', 'H', 'T', 'G', '#', 'M'},
	{'.', 'G', 'B', '$', 'p', ')', 'X', 'Y', '5', '5', '_', 'M', 'u', 'O', '~', ')'},
	{'t', 'i', 'q', '+', 'J', ',', '!', 'w', ')', 'X', '@', '&', '2', 'v', '9', 'T'},
	{'L', 'E', 'd', 'K', '.', 't', 'S', 'x', ']', 's', 'a', 'Z', 'b', '!', 'j', 'i'},
	{'p', 'o', '?', '+', ',', '<', 'B', 'S', '$', '<', '=', '4', 'J', 'u', 'G', '='},
	{'t', 'Q', 'E', 'k', '}', 'L', '*', '=', '^', 'f', 'O', 'V', '9', 'Y', 'S', '3'},
	{'8', '+', 'M', '1', 'm', 'e', '~', 'u', 'L', '$', '8', 'c', 'i', 'Y', '(', '$'},
	{':', 'H', '(', 'I', '+', '$', '+', ',', '4', '@', 'A', 'q', 'Z', 'g', '0', '+'},
}

var umidConstBlock1A = [20]byte{0x97, 0x6f, 0x65, 0x30, 0x46, 0x3a, 0xbf, 0x1c, 0xae, 0x10, 0x52, 0x87, 0xd3, 0x85, 0x24, 0xce, 0x60, 0xcf, 0x9f, 0xea}
var umidConstBlock1C = [20]byte{0x37, 0xb6, 0xa3, 0x6e, 0x52, 0xcb, 0x51, 0x37, 0xa9, 0x65, 0x2a, 0xd9, 0x56, 0xd0, 0x56, 0xaf, 0xe8, 0x6b, 0x47, 0xdd}
var umidConstBlock1D = [16]byte{0x55, 0x53, 0x47, 0xdd, 0xeb, 0x68, 0x6b, 0xa6, 0x52, 0xca, 0x51, 0x37, 0x61, 0x6d, 0x29, 0xda}
var umidConst1BWords = [4]uint32{0x12997b2f, 0x894cbd97, 0xc4a65ecb, 0xe2532f65}

// applyUMIDHeaders 把 UMID 三件套（+ MachineOS/Id/Hostname）写入头表。
//
// 生成失败（网络/上游抖动）时**只记 MachineOS/Hostname 等无风控依赖的项**，
// 不阻断调用（quota 等非风控强依赖端点仍可用）；签到侧会因缺 token 而拿不到活动，
// 由调用方按"未下发活动"提示。
func applyUMIDHeaders(headers map[string]string, cred Credential) {
	id, err := resolveUMID(cred)
	if err != nil || id == nil {
		return
	}
	headers["Cosy-MachineOS"] = id.MachineOS
	headers["Cosy-MachineId"] = id.MachineID
	headers["Cosy-MachineHostname"] = id.MachineHostname
	headers["Cosy-MachineToken"] = id.MachineToken
	headers["Cosy-MachineType"] = id.MachineType
	headers["Cosy-MachineCode"] = id.MachineCode
	headers["Cosy-Version"] = CosyVersion
}

// ResolveUMID 暴露给调用方（签到判定/面板诊断）：取该账号的 UMID 标识。
func ResolveUMID(cred Credential) (*UMIDIdentity, error) { return resolveUMID(cred) }

// resolveUMID 取缓存或向 UMID 服务申请。
func resolveUMID(cred Credential) (*UMIDIdentity, error) {
	uid := umidKey(cred)
	if v, ok := umidCache.Load(uid); ok {
		if e, ok2 := v.(*umidCacheEntry); ok2 && time.Since(e.fetchedAt) < umidCacheTTL && e.identity.MachineToken != "" {
			cp := e.identity
			return &cp, nil
		}
	}
	return refreshUMID(uid, 0)
}

func umidKey(cred Credential) string {
	if u := strings.TrimSpace(cred.UID); u != "" {
		return u
	}
	if tok := strings.TrimSpace(cred.AccessToken); tok != "" {
		sum := sha256.Sum256([]byte(tok))
		return hex.EncodeToString(sum[:8])
	}
	return "default-qoder-account"
}

// refreshUMID 向 UMID 服务申请并派生完整设备标识，写入缓存。
func refreshUMID(uid string, salt int) (*UMIDIdentity, error) {
	seedKey := fmt.Sprintf("%s#%d", uid, salt)
	pkt, err := buildUMIDRequestBody(seedKey, time.Now())
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, epUMIDRepPC, strings.NewReader(pkt.BodyB64))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", umidUserAgent)
	req.Header.Set("Content-Type", "text/plain;charset=UTF-8")
	// 复用短请求客户端（挂 Android 根证书池，见 http.go）。
	resp, err := ShortHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 2048)
	for i := 0; i < 8; i++ {
		n, rerr := resp.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if rerr != nil {
			break
		}
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("umid http %d", resp.StatusCode)
	}
	var payload struct {
		DT string `json:"dt"`
		EC int    `json:"ec"`
	}
	if err := json.Unmarshal(buf, &payload); err != nil {
		return nil, fmt.Errorf("umid json: %w", err)
	}
	if payload.EC != 200 || payload.DT == "" {
		return nil, fmt.Errorf("umid ec=%d", payload.EC)
	}
	token, err := decryptUMIDResponseDT(payload.DT)
	if err != nil {
		return nil, err
	}
	codes := deriveUMIDCodes(token, 91, 0)
	id := UMIDIdentity{
		MachineID:       uuidV5(seedKey),
		MachineHostname: pkt.HostName,
		MachineOS:       "x86_64_linux",
		MachineToken:    token,
		MachineType:     codes.MachineType,
		MachineCode:     codes.MachineCode,
	}
	umidCache.Store(uid, &umidCacheEntry{identity: id, fetchedAt: time.Now()})
	return &id, nil
}

// ── 报文构造 ──────────────────────────────────────────────────────────

type umidRequestPacket struct {
	BodyB64  string
	HostName string
}

type umidSectionSpec struct {
	Tag    byte
	Blocks []byte
	Mask   []byte
}

type umidDerivedCodes struct {
	MachineType string
	MachineCode string
}

// buildUMIDSection1B 构建 Section 1 (0x1b)：由种子派生的虚拟硬件画像。
func buildUMIDSection1B(sum [32]byte, now time.Time) ([]byte, string) {
	hexStr := hex.EncodeToString(sum[:])
	mac1 := "00163e" + hexStr[0:6]
	mac2 := "00163e" + hexStr[6:12]
	mac3 := "00163e" + hexStr[12:18]
	hostName := "qoder-" + hexStr[18:26]
	tsMS := strconv.FormatInt(now.UnixMilli(), 10)
	memTotal := 4096000 + int(binary.BigEndian.Uint16(sum[13:15]))*32
	memFree := 1200000 + int(binary.BigEndian.Uint16(sum[15:17]))*16
	memInfo := fmt.Sprintf(
		"MemTotal:        %d kB\nMemFree:         %d kB\nMemAvailable:    %d kB\nBuffers:           66568 kB\nCached:          1752368 kB\n",
		memTotal, memFree, memFree+1500000,
	)
	items := []string{
		"1000", tsMS, "0", "1", "4", "1.5.0",
		"Linux",
		fmt.Sprintf("Linux version 6.18.40.1-standard (root@%s) (gcc (GCC) 13.2.0) #1 SMP PREEMPT_DYNAMIC", hexStr[26:38]),
		"runtime-info-linux",
		"", "",
		mac1, mac1, "", mac1[:8], mac1,
		"", "", "",
		hostName,
		"", "",
		"00000000-0000-0000-0000-" + mac1,
		"00000000-0000-0000-0000-" + mac1,
		"", "", "", "",
		memInfo,
		"", "", "",
		fmt.Sprintf("%s    %s    %s    ", mac1, mac2, mac3),
		"", "", "", "", "", "", "", "", "", "",
	}
	var sec1Buf bytes.Buffer
	for _, it := range items {
		var lenBuf [2]byte
		binary.BigEndian.PutUint16(lenBuf[:], uint16(len(it)))
		sec1Buf.Write(lenBuf[:])
		sec1Buf.WriteString(it)
	}
	padded1B := umidPKCS7Pad(sec1Buf.Bytes(), 16)
	trans1B := make([]byte, len(padded1B))
	for off := 0; off < len(padded1B); off += 16 {
		encUMIDBlock1B(trans1B[off:off+16], padded1B[off:off+16])
	}
	return trans1B, hostName
}

// buildUMIDRequestBody 构造发往 repPc.json 的 Base64 加密报文。
func buildUMIDRequestBody(seedKey string, now time.Time) (*umidRequestPacket, error) {
	sum := sha256.Sum256([]byte("qoder-umid-" + seedKey))
	trans1B, hostName := buildUMIDSection1B(sum, now)
	s0 := wrapUMIDSection(umidSectionSpec{Tag: 0x1a, Blocks: umidConstBlock1A[:], Mask: sum[0:4]})
	s1 := wrapUMIDSection(umidSectionSpec{Tag: 0x1b, Blocks: trans1B, Mask: sum[4:8]})
	s2 := wrapUMIDSection(umidSectionSpec{Tag: 0x1c, Blocks: umidConstBlock1C[:], Mask: sum[8:12]})
	s3 := wrapUMIDSection(umidSectionSpec{Tag: 0x1d, Blocks: umidConstBlock1D[:], Mask: sum[12:16]})
	sections := bytes.Join([][]byte{s0, s1, s2, s3}, nil)
	var outerXK [4]byte
	if _, err := rand.Read(outerXK[:]); err != nil {
		copy(outerXK[:], sum[16:20])
	}
	totalLen := uint32(12 + len(sections))
	fullPlain := make([]byte, totalLen)
	copy(fullPlain[0:4], []byte{0xcf, 0xcd, 0x00, 0x2b})
	copy(fullPlain[4:8], outerXK[:])
	binary.BigEndian.PutUint32(fullPlain[8:12], totalLen)
	for i := 0; i < len(sections); i++ {
		fullPlain[12+i] = sections[i] ^ outerXK[i&3]
	}
	var zBuf bytes.Buffer
	zw := zlib.NewWriter(&zBuf)
	if _, err := zw.Write(fullPlain); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	const keyIdx = 7
	cipherBytes, err := aes128CBCEncrypt(zBuf.Bytes(), umidAESKeys[keyIdx][:])
	if err != nil {
		return nil, err
	}
	out := make([]byte, 1+len(cipherBytes))
	out[0] = byte(keyIdx + 1)
	copy(out[1:], cipherBytes)
	return &umidRequestPacket{
		BodyB64:  base64.StdEncoding.EncodeToString(out),
		HostName: hostName,
	}, nil
}

// decryptUMIDResponseDT 解密响应 dt 字段 → eeid（即 machineToken）。
func decryptUMIDResponseDT(dtB64 string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(dtB64)
	if err != nil {
		return "", fmt.Errorf("umid dt base64: %w", err)
	}
	if len(raw) < 17 {
		return "", fmt.Errorf("umid dt too short")
	}
	idx := int(raw[0]) - 1
	if idx < 0 || idx >= len(umidAESKeys) {
		return "", fmt.Errorf("umid key index out of range: %d", idx)
	}
	plain, err := aes128CBCDecrypt(raw[1:], umidAESKeys[idx][:])
	if err != nil {
		return "", err
	}
	var inner struct {
		EEID string `json:"eeid"`
	}
	if err := json.Unmarshal(plain, &inner); err != nil {
		return "", fmt.Errorf("umid eeid parse: %w", err)
	}
	if inner.EEID == "" {
		return "", fmt.Errorf("umid empty eeid")
	}
	return inner.EEID, nil
}

// deriveUMIDCodes 由 machineToken 派生 machineType / machineCode（xxh64）。
func deriveUMIDCodes(machineToken string, vmCode, pct int) umidDerivedCodes {
	h1 := fmt.Sprintf("%016x", xxh64Sum([]byte(machineToken)))
	machineType := fmt.Sprintf("%s%02d%s", h1[:8], vmCode, h1[8:])
	p := pct
	if p >= 51 {
		p--
	}
	h2 := fmt.Sprintf("%016x", xxh64Sum([]byte(machineType)))
	machineCode := fmt.Sprintf("%s%02d%s", h2[:8], p, h2[8:])
	return umidDerivedCodes{MachineType: machineType, MachineCode: machineCode}
}

// ── 密码学原语 ────────────────────────────────────────────────────────

// encUMIDBlock1B 对 16 字节分块做字级循环移位 + 常量异或（Section 0x1b 编码）。
func encUMIDBlock1B(dst, src []byte) {
	var w [4]uint32
	for i := 0; i < 4; i++ {
		w[i] = binary.LittleEndian.Uint32(src[i*4 : (i+1)*4])
	}
	x1 := [4]uint32{w[2], w[3], w[0], w[1]}
	var comb [4]uint32
	for i := 0; i < 4; i++ {
		comb[i] = (w[i] << 17) | (x1[i] >> 15)
	}
	shuf := [4]uint32{comb[1], comb[2], comb[3], comb[0]}
	for i := 0; i < 4; i++ {
		binary.LittleEndian.PutUint32(dst[i*4:(i+1)*4], shuf[i]^umidConst1BWords[i])
	}
}

// wrapUMIDSection 把变换后分块附加 4 字节掩码，封装为 cfcd 段。
func wrapUMIDSection(spec umidSectionSpec) []byte {
	slen := uint32(len(spec.Blocks) + 11)
	out := make([]byte, slen)
	out[0] = 0xcf
	out[1] = 0xcd
	binary.BigEndian.PutUint32(out[2:6], slen)
	out[6] = spec.Tag
	copy(out[7:11], spec.Mask[:4])
	for i := 0; i < len(spec.Blocks); i++ {
		out[11+i] = spec.Blocks[i] ^ spec.Mask[(i+2)&3]
	}
	return out
}

// umidPKCS7Pad PKCS#7 填充。
func umidPKCS7Pad(data []byte, blockSize int) []byte {
	pad := blockSize - (len(data) % blockSize)
	return append(append([]byte(nil), data...), bytes.Repeat([]byte{byte(pad)}, pad)...)
}

// aes128CBCEncrypt AES-128-CBC，key 兼作 IV。
func aes128CBCEncrypt(plain, key []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	padded := umidPKCS7Pad(plain, aes.BlockSize)
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, key).CryptBlocks(out, padded)
	return out, nil
}

// aes128CBCDecrypt AES-128-CBC 解密 + 严格 PKCS#7 去填充。
func aes128CBCDecrypt(ct, key []byte) ([]byte, error) {
	if len(ct) == 0 || len(ct)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("cipher length %d not aligned", len(ct))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, key).CryptBlocks(out, ct)
	pad := int(out[len(out)-1])
	if pad < 1 || pad > aes.BlockSize || pad > len(out) {
		return nil, fmt.Errorf("invalid pkcs7 pad %d", pad)
	}
	for i := len(out) - pad; i < len(out); i++ {
		if int(out[i]) != pad {
			return nil, fmt.Errorf("corrupted pkcs7 pad")
		}
	}
	return out[:len(out)-pad], nil
}

// xxh64Sum 标准 XXH64（seed=0）。
func xxh64Sum(data []byte) uint64 {
	n := len(data)
	idx := 0
	var h uint64
	if n >= 32 {
		var seed uint64
		v1 := seed + xxhPrime1 + xxhPrime2
		v2 := seed + xxhPrime2
		v3 := seed
		v4 := seed - xxhPrime1
		for idx <= n-32 {
			v1 = bits.RotateLeft64(v1+binary.LittleEndian.Uint64(data[idx:idx+8])*xxhPrime2, 31) * xxhPrime1
			v2 = bits.RotateLeft64(v2+binary.LittleEndian.Uint64(data[idx+8:idx+16])*xxhPrime2, 31) * xxhPrime1
			v3 = bits.RotateLeft64(v3+binary.LittleEndian.Uint64(data[idx+16:idx+24])*xxhPrime2, 31) * xxhPrime1
			v4 = bits.RotateLeft64(v4+binary.LittleEndian.Uint64(data[idx+24:idx+32])*xxhPrime2, 31) * xxhPrime1
			idx += 32
		}
		h = bits.RotateLeft64(v1, 1) + bits.RotateLeft64(v2, 7) + bits.RotateLeft64(v3, 12) + bits.RotateLeft64(v4, 18)
		for _, v := range [4]uint64{v1, v2, v3, v4} {
			k := bits.RotateLeft64(v*xxhPrime2, 31) * xxhPrime1
			h = (h^k)*xxhPrime1 + xxhPrime4
		}
	} else {
		h = xxhPrime5
	}
	h += uint64(n)
	for idx <= n-8 {
		k1 := bits.RotateLeft64(binary.LittleEndian.Uint64(data[idx:idx+8])*xxhPrime2, 31) * xxhPrime1
		h = bits.RotateLeft64(h^k1, 27)*xxhPrime1 + xxhPrime4
		idx += 8
	}
	if idx <= n-4 {
		h = bits.RotateLeft64(h^uint64(binary.LittleEndian.Uint32(data[idx:idx+4]))*xxhPrime1, 23)*xxhPrime2 + xxhPrime3
		idx += 4
	}
	for idx < n {
		h = bits.RotateLeft64(h^uint64(data[idx])*xxhPrime5, 11) * xxhPrime1
		idx++
	}
	h ^= h >> 33
	h *= xxhPrime2
	h ^= h >> 29
	h *= xxhPrime3
	h ^= h >> 32
	return h
}

// uuidV5 生成 UUIDv5（SHA-1，名字空间版），替代第三方 google/uuid。
//
// 与 google/uuid.NewSHA1(uuid.NameSpaceDNS, name) 等价：对
// `namespaceUUIDBytes || name` 做 SHA-1，取前 16 字节，置版本位(5)与变体位。
// 这里用 DNS 名字空间常量（6ba7b810-9dad-11d1-80b4-00c04fd430c8）。
func uuidV5(name string) string {
	ns := [16]byte{0x6b, 0xa7, 0xb8, 0x10, 0x9d, 0xad, 0x11, 0xd1,
		0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8}
	h := sha1.New()
	h.Write(ns[:])
	h.Write([]byte(name))
	sum := h.Sum(nil)
	var u [16]byte
	copy(u[:], sum[:16])
	u[6] = (u[6] & 0x0f) | 0x50 // 版本 5
	u[8] = (u[8] & 0x3f) | 0x80 // RFC 4122 变体
	return fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
}
