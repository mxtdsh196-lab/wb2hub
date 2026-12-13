package server

// xhx_model_meta.go从目录缓存里取单模型的元数据（3.86）。
//
//为什么单独一个函数：思考转译（xiaohuanxiong.ApplyThinking）需要该模型的
// can_disable / display_levels，而这些只在 model_catalog里。
//拿不到就**不转译**（返回 false）——宁可按上游默认跑，也不猜参数。

import (
 "context"

 "workbuddy2api/internal/xiaohuanxiong"
)

// xhxModelMeta按 model id找目录元数据。
//
// token为空或目录探测失败 → (零值, false)，调用方跳过转译。
func xhxModelMeta(ctx context.Context, client *xiaohuanxiong.Client, token, model string) (xiaohuanxiong.Model, bool) {
 if client == nil || model == "" {
 return xiaohuanxiong.Model{}, false
 }
 // CachedModels内部有 TTL缓存与负缓存，命中时不产生上游请求。
 models, _ := client.CachedModels(ctx, token)
 for _, m := range models {
 if m.ID == model {
 return m, true
 }
 }
 return xiaohuanxiong.Model{}, false
}
