package main

// mc_probe —— 实测 monkeycode 的 task 复用到底省不省时间（3.77 诊断用）。
//
// 目的：用户反馈「monkeycode 怎么还是这么慢」。上一版接了 NewRound 复用，
// 但从未量化验证过。这个探针要回答三个问题：
//
//	① 建新 task（Chat）的 TTFB 是多少
//	② 同一 task 复用（NewRound）的 TTFB 是多少
//	③ 复用后上游是否真的保留上下文（看 used 是否只小幅增长）
//
// ★不写进生产代码：只在本地手工跑，验证完即弃（放 cmd/mcprobe）。
//
// 用法：
//
//	go run ./cmd/mcprobe -uid <账号uid> -model <modelID>
//	go run ./cmd/mcprobe -uid <uid> -model <id> -rounds 3 -text "回 OK"

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"workbuddy2api/internal/auth"
	"workbuddy2api/internal/monkeycode"
)

func main() {
	uid := flag.String("uid", "", "monkeycode 账号 UID（auth 文件名里的数字）")
	model := flag.String("model", "", "modelID（如 claude-sonnet-4-5）")
	authDir := flag.String("auth", "/data/user/0/com.wb2hub.app/files/auths", "auth 目录")
	text := flag.String("text", "回 OK", "每轮发送的文本")
	rounds := flag.Int("rounds", 3, "复用轮数（含首轮建 task）")
	flag.Parse()

	if *uid == "" || *model == "" {
		fmt.Fprintln(os.Stderr, "必须给 -uid 与 -model")
		os.Exit(2)
	}

	path := ""
	matches, _ := filepath.Glob(filepath.Join(*authDir, "*"+*uid+"*.json"))
	if len(matches) > 0 {
		path = matches[0]
	}
	if path == "" {
		fmt.Fprintf(os.Stderr, "在 %s 里找不到 uid=%s 的账号\n", *authDir, *uid)
		os.Exit(2)
	}
	raw, rerr := os.ReadFile(path)
	if rerr != nil {
		fmt.Fprintf(os.Stderr, "read auth: %v\n", rerr)
		os.Exit(1)
	}
	a, err := auth.Parse(raw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "parse auth: %v\n", err)
		os.Exit(1)
	}
	cred, ok := monkeycode.ParseCredential(a.MonkeycodeRaw())
	if !ok {
		fmt.Fprintln(os.Stderr, "该账号没有可用的 monkeycode 凭据段")
		os.Exit(1)
	}

	c := &monkeycode.Client{}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	var taskID string
	var prevUsed int
	for i := 0; i < *rounds; i++ {
		start := time.Now()
		var firstText time.Time
		onText := func(string) {
			if firstText.IsZero() {
				firstText = time.Now()
			}
		}
		onThought := func(string) {}

		var res *monkeycode.StreamResult
		var cerr error
		if i == 0 || taskID == "" {
			// 首轮：建新 task
			res, cerr = c.Chat(ctx, cred, *model, "", *text, onText, onThought)
		} else {
			// 后续轮：复用
			res, cerr = c.NewRound(ctx, cred, taskID, *text, onText, onThought)
		}
		elapsed := time.Since(start)
		if cerr != nil {
			fmt.Printf("round %d ✗ %v（耗时 %v）\n", i+1, cerr, elapsed.Round(time.Millisecond))
			if i > 0 {
				// 复用失败就是关键结论：清掉 taskID，下一轮重建
				taskID = ""
			}
			continue
		}
		ttfb := time.Duration(0)
		if !firstText.IsZero() {
			ttfb = firstText.Sub(start)
		}
		delta := ""
		if prevUsed > 0 && res.Used > 0 {
			delta = fmt.Sprintf(" used +%d", res.Used-prevUsed)
		}
		mode := "新建"
		if i > 0 && taskID != "" {
			mode = "复用"
		}
		fmt.Printf("round %d [%s] ✓ 总耗时 %v / TTFB %v / task=%s used=%d%s\n",
			i+1, mode, elapsed.Round(time.Millisecond), ttfb.Round(time.Millisecond),
			short(res.TaskID), res.Used, delta)
		taskID = res.TaskID
		prevUsed = res.Used
	}
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12] + "…"
	}
	return s
}