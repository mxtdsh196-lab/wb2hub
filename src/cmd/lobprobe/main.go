package main

// lobprobe实测 lobsterai.RefreshWebSession（临时诊断工具）。
//
//用法：go run ./cmd/lobprobe "<网易通行证cookie>"
//成功会打印新 session的前后各6位与过期时间。

import (
 "context"
 "fmt"
 "os"
 "strings"
 "time"

 "workbuddy2api/internal/lobsterai"
)

func mask(s string) string {
 if len(s) <=12 { return s }
 return s[:6] + "..." + s[len(s)-6:]
}

func main() {
 if len(os.Args) <2 {
 fmt.Println("用法: lobprobe <网易通行证cookie>")
 os.Exit(2)
 }
 raw := strings.TrimSpace(os.Args[1])
 ctx, cancel := context.WithTimeout(context.Background(),45*time.Second)
 defer cancel()
 c := &lobsterai.Client{}
 sess, err := c.RefreshWebSession(ctx, raw)
 if err != nil {
 fmt.Println("FAIL:", err)
 os.Exit(1)
 }
 fmt.Println("OK")
 fmt.Println(" session =", mask(sess.Value))
 fmt.Println(" expires =", sess.ExpiresAt.Format(time.RFC3339))
 fmt.Println(" yid =", sess.YID)
 fmt.Println(" username=", sess.Username)

 //用新 session反向验证一次
 st, verr := c.CheckWebSession(ctx, sess.CookieString())
 if verr != nil {
 fmt.Println(" verify FAIL:", verr)
 os.Exit(1)
 }
 fmt.Println(" verify =", st)
}
