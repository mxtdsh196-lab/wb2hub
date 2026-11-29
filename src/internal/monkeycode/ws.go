package monkeycode

// ws.go纯标准库 WebSocket客户端。
//
//为什么不用 gorilla/websocket：本工程 APK内只有一个静态 Go二进制、零第三方依赖
//（与 internal/qoder的 COSY、internal/trae同风格）。握手与帧格式都很小，
//自己实现反而少一个供应链面。
//
//实测要点（monkeycode两站）：
// -握手用 Cookie鉴权，**不需要 Origin/子协议**（带了也无害）；
// -服务端每几秒发一次 ping（opcode0x9），客户端**必须回 pong**，
//否则长任务会被判断成死连接；
// -正文是 text帧里的 JSON，其中 data字段是 **base64(JSON)**。

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"workbuddy2api/internal/androidtls"
)

// WSConn一条已升级的 WebSocket连接。
type WSConn struct {
	conn net.Conn
	br   *bufio.Reader
	mu   sync.Mutex
}

// DialWS建立 wss连接并完成握手。
//
// hdr里放 Cookie等鉴权头；rawURL形如 wss://host/path?query。
func DialWS(ctx context.Context, rawURL string, hdr map[string]string) (*WSConn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	host := u.Host
	if !strings.Contains(host, ":") {
		host += ":443"
	}
	d := &tls.Dialer{Config: &tls.Config{
		ServerName: u.Hostname(),
		//★必须挂 Android 根证书池：本二进制 CGO_ENABLED=0 静态编译，
		//没有内置 CA，裸 tls.Dial 会报 x509: certificate signed by unknown authority
		//（实测第一次接 MonkeyCode 就在这里 503）。与 internal/minimax/qoder 同源。
		RootCAs:    androidtls.RootCAs(),
	}}
	c, err := d.DialContext(ctx, "tcp", host)
	if err != nil {
		return nil, fmt.Errorf("ws dial: %w", err)
	}
	keyBytes := make([]byte, 16)
	if _, err := rand.Read(keyBytes); err != nil {
		c.Close()
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(keyBytes)
	var b strings.Builder
	b.WriteString("GET " + u.RequestURI() + " HTTP/1.1\r\n")
	b.WriteString("Host: " + u.Host + "\r\n")
	b.WriteString("Upgrade: websocket\r\nConnection: Upgrade\r\n")
	b.WriteString("Sec-WebSocket-Key: " + key + "\r\n")
	b.WriteString("Sec-WebSocket-Version:13\r\n")
	for k, v := range hdr {
		b.WriteString(k + ": " + v + "\r\n")
	}
	b.WriteString("\r\n")
	if _, err := c.Write([]byte(b.String())); err != nil {
		c.Close()
		return nil, fmt.Errorf("ws handshake write: %w", err)
	}
	br := bufio.NewReaderSize(c, 64<<10)
	status, err := br.ReadString('\n')
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("ws handshake read: %w", err)
	}
	if !strings.Contains(status, "101") {
		c.Close()
		return nil, fmt.Errorf("ws upgrade rejected: %s", strings.TrimSpace(status))
	}
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	want := base64.StdEncoding.EncodeToString(sum[:])
	got := ""
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			c.Close()
			return nil, fmt.Errorf("ws handshake headers: %w", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if strings.HasPrefix(strings.ToLower(line), "sec-websocket-accept:") {
			got = strings.TrimSpace(line[len("sec-websocket-accept:"):])
		}
	}
	if got != "" && got != want {
		c.Close()
		return nil, fmt.Errorf("ws accept mismatch")
	}
	return &WSConn{conn: c, br: br}, nil
}

// ReadMessage读一帧并返回（opcode, payload）。
//
// 自动回 pong（对0x9），调用方只需关心0x1(text)/0x8(close)。
func (w *WSConn) ReadMessage() (byte, []byte, error) {
	h1, err := w.br.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	h2, err := w.br.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	op := h1 & 0x0f
	masked := h2&0x80 != 0
	ln := int(h2 & 0x7f)
	switch ln {
	case 126:
		b1, err := w.br.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		b2, err := w.br.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		ln = int(b1)<<8 | int(b2)
	case 127:
		var v int64
		for i := 0; i < 8; i++ {
			x, err := w.br.ReadByte()
			if err != nil {
				return 0, nil, err
			}
			v = v<<8 | int64(x)
		}
		ln = int(v)
	}
	var mask []byte
	if masked {
		mask = make([]byte, 4)
		for i := 0; i < 4; i++ {
			x, err := w.br.ReadByte()
			if err != nil {
				return 0, nil, err
			}
			mask[i] = x
		}
	}
	payload := make([]byte, ln)
	for i := 0; i < ln; i++ {
		x, err := w.br.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		if masked {
			x ^= mask[i%4]
		}
		payload[i] = x
	}
	switch op {
	case 0x9:
		_ = w.WriteFrame(0xA, payload)
		return op, nil, nil
	case 0x8:
		return op, payload, fmt.Errorf("ws closed by peer")
	}
	return op, payload, nil
}

// WriteFrame写一帧（客户端帧必须掩码）。
func (w *WSConn) WriteFrame(op byte, payload []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	var hdr []byte
	hdr = append(hdr, 0x80|op)
	n := len(payload)
	switch {
	case n < 126:
		hdr = append(hdr, 0x80|byte(n))
	case n <= 0xffff:
		hdr = append(hdr, 0x80|126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, 0x80|127, 0, 0, 0, 0, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	}
	mask := make([]byte, 4)
	if _, err := rand.Read(mask); err != nil {
		return err
	}
	hdr = append(hdr, mask...)
	buf := make([]byte, 0, len(hdr)+n)
	buf = append(buf, hdr...)
	for i := 0; i < n; i++ {
		buf = append(buf, payload[i]^mask[i%4])
	}
	_, err := w.conn.Write(buf)
	return err
}

// WriteText发送一帧文本。
func (w *WSConn) WriteText(s string) error { return w.WriteFrame(0x1, []byte(s)) }

// SetDeadline设置读超时（长任务里按需续期）。
func (w *WSConn) SetDeadline(t time.Time) error { return w.conn.SetDeadline(t) }

// Close关闭连接。
func (w *WSConn) Close() error { return w.conn.Close() }
