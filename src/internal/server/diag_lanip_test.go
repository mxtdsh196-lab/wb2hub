// diag_lanip_test.go 接口分类判据（2.90）。
//
// ★ 为什么这个分类值得单独测：
//
// 修复前的 localIPv4s 用 sort.Strings(out) 排序。设备同时连着
// Wi-Fi（192.168.1.50）与移动数据（10.7.176.106）时，'1'=='1' 且
// 第二位 '0' < '9'，于是**蜂窝地址排到了第一位**。面板取 lan_ips[0]
// 展示，用户拿到的就是 http://10.7.176.106:7863 —— 同局域网的电脑
// 根本连不上，而它长得像个正常私网地址，用户只会以为是自己网络的问题。
//
// 现场实测（2.90 装机后）：base_url = http://10.7.176.106:7863，
// 而 ip addr 显示 wlan0=192.168.1.50 好好的。
//
// 所以现在按**接口名**分类排序：局域网的排前，蜂窝的排后。
// 这里测的是那两个判据本身（isLANIface / isCellularIface），
// 不是测试里复制的前缀表 —— 复制规则就等于测复制品，规则改了也不会红。
package server

import "testing"

// TestIsLANIface 局域网类接口识别。
func TestIsLANIface(t *testing.T) {
	want := map[string]bool{
		// 真实设备上出现过的
		"wlan0": true,
		"rmnet_data3": false,
		// 其他常见形态
		"wlan1":   true,
		"ap0":     true,
		"softap0": true,
		"eth0":    true,
		"brwlan0": true,
		// 蜂窝：不能被误判成局域网
		"rmnet_data0": false,
		"rmnet_ipa0":  false,
		"ccmni0":      false,
		"clat4":       false,
		"pdp0":        false,
		"wwan0":       false,
		// 未知接口不应被当作局域网
		"p2p0":     false,
		"dummy0":   false,
		"tun0":     false,
		"lo":       false,
		"":         false,
		"WLAN0":    true, // 大小写不敏感
		"Rmnet_1":  false,
	}
	for name, exp := range want {
		if got := isLANIface(name); got != exp {
			t.Errorf("isLANIface(%q) = %v, want %v", name, got, exp)
		}
	}
}

// TestIsCellularIface 蜂窝接口识别。
//
// ★ 为什么必须单独识别：蜂窝网段也常是 10.x（私网），
// 光看 IP 段分不出来。只有看接口名才知道它对局域网不可达。
func TestIsCellularIface(t *testing.T) {
	want := map[string]bool{
		"rmnet_data3": true, // 真实设备
		"rmnet_data0": true,
		"rmnet_ipa0":  true,
		"ccmni0":      true, // 联发科
		"clat4":       true, // 464xlat
		"pdp0":        true,
		"wwan0":       true,
		"wlan0":       false,
		"eth0":        false,
		"p2p0":        false,
		"lo":          false,
		"":            false,
		"RMNET_DATA3": true, // 大小写不敏感
	}
	for name, exp := range want {
		if got := isCellularIface(name); got != exp {
			t.Errorf("isCellularIface(%q) = %v, want %v", name, got, exp)
		}
	}
}

// TestIfaceClassifyMutuallyExclusive 两个判据不得同时为真。
//
// 若某个前缀同时进了两张表（比如以后加了 "ap" 到蜂窝表），
// 分类结果会取决于判断顺序，变成隐性 bug。这里直接锁住互斥性。
func TestIfaceClassifyMutuallyExclusive(t *testing.T) {
	names := []string{
		"wlan0", "ap0", "softap0", "eth0", "brwlan0", "swlan0",
		"rmnet_data3", "ccmni0", "pdp0", "clat4", "v4-rmnet0", "wwan0",
		"p2p0", "dummy0", "lo", "",
	}
	for _, n := range names {
		if isLANIface(n) && isCellularIface(n) {
			t.Errorf("%q 同时被判为局域网与蜂窝 —— 分类表有重叠", n)
		}
	}
}

// TestWifiWouldRankBeforeCellular 复现一线现场的排序结果。
//
// 用真实出现过的两个网卡验证：按接口名分组后 Wi-Fi 一定在前。
// 这条不改生产逻辑（localIPv4s 里有实际 IO），只验证分类判据
// 能得出正确排序 —— 真正的端到端由装机后的 /admin/share/status 验证。
func TestWifiWouldRankBeforeCellular(t *testing.T) {
	type entry struct{ name, ip string }
	have := []entry{
		{"rmnet_data3", "10.7.176.106"},
		{"wlan0", "192.168.1.50"},
	}

	rank := func(e entry) int {
		if isCellularIface(e.name) {
			return 2
		}
		if isLANIface(e.name) {
			return 0
		}
		return 1
	}

	// 按 rank 稳定分组（与生产逻辑同构）
	var ordered []entry
	for r := 0; r <= 2; r++ {
		for _, e := range have {
			if rank(e) == r {
				ordered = append(ordered, e)
			}
		}
	}
	if len(ordered) == 0 || ordered[0].ip != "192.168.1.50" {
		t.Fatalf("排序后首项 = %v, want 192.168.1.50（Wi-Fi 必须优先于蜂窝）", ordered)
	}

	// 反证：纯字符串排序给出的是错误答案。
	// 把这一点写进测试，让「为什么不能用 sort.Strings」有据可查。
	if !("10.7.176.106" < "192.168.1.50") {
		t.Fatal("前提变了：字符串排序不再把 10.x 排在 192.168.x 之前，本测试可删")
	}
}