// tool_pairing.go 出站请求体的孤儿 tool_call↔tool 配对清理 + tool 结果块重排
// （吸收参考仓库 sse.ts:91-123 resolveToolPairing 语义，适配网关的 OpenAI wire 消息形态）。
//
// 背景：OpenAI 兼容协议要求带 tool_calls 的 assistant 消息，其每一个 tool_call id
// 都必须有对应的一条 role:tool 结果消息；反之 role:tool 消息也必须有对应的前置
// tool_call。缺任一侧，上游都会以 HTTP 400 拒绝整个请求。
//
// 工具执行失败时（参数非法、超时、工具不存在……）客户端会把 assistant 的 tool_calls
// 持久化进会话历史，却写不回结果消息。这条坏历史随后被每次请求原样重放——上游对之后
// 每一条用户消息都返回 400，整条会话报废。网关是最后一道防线：发出请求前剔除无法配对
// 的条目让会话自愈，宁可丢一轮工具上下文，也好过整条会话死亡。
package upstream

// repackToolResultBlocks 把插在 assistant.tool_calls 与其 tool 结果之间的非 tool 消息
// 挪到整组之后，保证同一批 tool_call 的结果在 wire 上连续。
//
// 背景：Codex 的 image_resize_notice 特性会把 <image_resize_notice> 作为一条
// developer/system 消息插在 tool 输出后面。并行调用时它插在两份 tool 结果中间：
//
//	assistant tool_calls=[c00 c01]
//	tool c00
//	developer <image_resize_notice>   <- 插在中间
//	tool c01
//
// OpenAI 兼容协议要求 tool 结果紧跟 assistant，中间插任何消息都算配对断裂，上游判
// 11148（tool_call_sequence_broken）并顶死整条会话。这里只调顺序、不改内容：
//
//	assistant tool_calls=[c00 c01] | tool c00 | X | tool c01
//	→ assistant tool_calls=[c00 c01] | tool c00 | tool c01 | X
//
// 结果顺序保持不变（同批 tool_call 的原相对顺序 = 结果顺序），不引入新的顺序敏感
// 问题。无插入消息时零改动零分配（返回原 slice）。
func repackToolResultBlocks(messages []any) ([]any, bool) {
	if len(messages) < 3 {
		return messages, false
	}
	out := make([]any, 0, len(messages))
	changed := false
	i := 0
	for i < len(messages) {
		m, ok := messages[i].(map[string]any)
		if !ok || m["role"] != "assistant" {
			out = append(out, messages[i])
			i++
			continue
		}
		tcs, hasCalls := m["tool_calls"].([]any)
		if !hasCalls || len(tcs) == 0 {
			out = append(out, messages[i])
			i++
			continue
		}
		want := map[string]bool{}
		for _, tci := range tcs {
			if tc, ok := tci.(map[string]any); ok {
				if id, _ := tc["id"].(string); id != "" {
					want[id] = true
				}
			}
		}
		// 收集紧随其后（允许被其他消息打断）的同批 tool 结果，按原相对顺序。
		out = append(out, messages[i])
		i++
		var results []any
		var between []any
		sawNonTool := false
		for i < len(messages) {
			mm, ok := messages[i].(map[string]any)
			if !ok {
				break
			}
			role, _ := mm["role"].(string)
			if role == "tool" {
				id, _ := mm["tool_call_id"].(string)
				if !want[id] {
					break
				}
				results = append(results, messages[i])
				if sawNonTool {
					changed = true
				}
				i++
				continue
			}
			if len(results) == 0 {
				break // assistant 后没有结果：交由 cleanupOrphanToolCalls 处理
			}
			// 下一组 assistant.tool_calls 是新的组头，绝不能当插入物吞掉：一旦被收进
			// between，它永远不再被外层循环当作组头处理，它自己那批结果也就永远得不
			// 到重排（真实会话 msg[181] 正是这样漏掉的）。必须 break 交还外层循环。
			if role == "assistant" {
				if next, _ := mm["tool_calls"].([]any); len(next) > 0 {
					break
				}
			}
			// 同批结果尚未收齐时，中间消息视为插入物，暂存待后移。
			between = append(between, messages[i])
			sawNonTool = true
			i++
		}
		out = append(out, results...)
		out = append(out, between...)
	}
	if !changed {
		return messages, false
	}
	return out, true
}

// cleanupOrphanToolCalls 剔除无法配对的 tool_call 与 tool 结果（所有模型，独立于
// deepseek-only 的 sanitize 开关）。语义对齐参考仓库 resolveToolPairing：
//
//   - 收集全线 role:tool 消息的 tool_call_id（结果集）与 assistant.tool_calls[].id（调用集）；
//   - 一批 assistant.tool_calls 按 keepCalls 对称裁剪：只留有结果配对的调用（部分保留
//     不会留下无结果的 tool_call），过滤后为空才删掉整个 tool_calls 键；
//   - role:tool 只在对应 tool_call 被保留时才保留，否则删除整条消息；
//   - 无任何工具流量 → 原 slice 原样返回，changed=false（零分配零改动）。
//
// 这是「让请求通过」的安全网：只要存在合法配对就整段保留这些字段，绝不吞掉正确配对。
// 返回清理后的 slice（无改动时等于原 slice，勿依赖其是否新分配）及是否发生删除。
func cleanupOrphanToolCalls(messages []any) ([]any, bool) {
	if len(messages) == 0 {
		return messages, false
	}

	// ★ 3.12：判据从「集合配对」改为「序列配对」。
	//
	// 原实现收集全局 callIDs / resultIDs 两个集合，keepCalls = 交集，
	// 于是**只判 id 在两边都出现过**，完全不看顺序。这漏掉了上游真正校验的东西：
	//
	//	OpenAI 协议要求每条 role:tool 必须能**向前回溯**到最近的
	//	assistant.tool_calls（且该 call 的 id 要在其中）。是**序列语义**，
	//	不是集合语义。
	//
	// 实测漏网场景（2026-10-24，qoder:dfmodel，带 tools）：
	//
	//	{"role":"user","content":"hi"},
	//	{"role":"tool","tool_call_id":"c1","content":"r1"},      ← 在前
	//	{"role":"assistant","tool_calls":[{"id":"c1",...}]}      ← 在后
	//
	// 集合判据认为 c1 双侧齐全 → 放行；上游按序列判「tool 前面没有
	// tool_calls」→ 400 "Messages with role 'tool' must be a response to a
	// preceding message with 'tool_calls'"。
	//
	// 现在改为**单遍顺序扫描**：维护「当前仍待回结果的 call id 集合」，
	//
	//	assistant.tool_calls → 把这些 id 加入 pending
	//	role:tool           → 只有当 id ∈ pending 才保留，并从 pending 移除
	//	                     （同 id 的第二条结果视为重复 → 删）
	//	其它角色             → 不影响 pending
	//
	// 扫完后 pending 里剩下的 = 没有结果的 call → 从对应 assistant 里裁掉。
	//
	// 这个判据同时覆盖原来那两种情形（无结果的 call、无 call 的结果），
	// 又补上了顺序颠倒和重复结果。代价是两遍扫描（先算 pending 生命周期，
	// 再重建 slice）—— 消息数在百级，可忽略。
	pending := map[string]int{}             // 当前待回结果的 call id → 剩余需要的结果数
	dropTool := make([]bool, len(messages)) // 该条 role:tool 是否删除
	survived := map[string]bool{}           // 最终至少收到过一条合法结果的 call id

	for i, m := range messages {
		msg, ok := m.(map[string]any)
		if !ok {
			continue
		}
		switch msg["role"] {
		case "assistant":
			if tcs, ok := msg["tool_calls"].([]any); ok {
				for _, tci := range tcs {
					tc, ok := tci.(map[string]any)
					if !ok {
						continue
					}
					if id, ok := tc["id"].(string); ok && id != "" {
						pending[id]++
					}
				}
			}
		case "tool":
			id, _ := msg["tool_call_id"].(string)
			if id == "" || pending[id] == 0 {
				// 没有前置 tool_calls（或该 id 已被前面的结果消费完）→ 孤儿/重复
				dropTool[i] = true
				continue
			}
			pending[id]--
			survived[id] = true
		}
	}

	// 无任何工具流量：原样返回（零改动，保持原契约）。
	if len(pending) == 0 && !anyTrue(dropTool) {
		return messages, false
	}

	changed := false

	// 1) assistant.tool_calls：裁掉最终没收到结果的 call（按 survived 判）。
	for _, m := range messages {
		msg, ok := m.(map[string]any)
		if !ok {
			continue
		}
		if role, _ := msg["role"].(string); role != "assistant" {
			continue
		}
		tcs, ok := msg["tool_calls"].([]any)
		if !ok || len(tcs) == 0 {
			continue
		}
		keptCalls := make([]any, 0, len(tcs))
		for _, tci := range tcs {
			tc, ok := tci.(map[string]any)
			if !ok {
				continue
			}
			id, _ := tc["id"].(string)
			// 无 id 的 call 一律丢弃：上游无法配对，且我们也没法判它是谁的。
			if id != "" && survived[id] {
				keptCalls = append(keptCalls, tc)
			}
		}
		if len(keptCalls) == len(tcs) {
			continue // 整批齐全：零改动
		}
		changed = true
		if len(keptCalls) == 0 {
			delete(msg, "tool_calls")
			continue
		}
		msg["tool_calls"] = keptCalls
	}

	// 2) role:tool 结果：删掉 dropTool 标记的（孤儿 / 重复）。
	kept := make([]any, 0, len(messages))
	for i, m := range messages {
		if dropTool[i] {
			changed = true
			continue
		}
		kept = append(kept, m)
	}

	if !changed {
		return messages, false
	}
	return kept, true
}

// anyTrue 判断 bool 切片里是否有 true（小工具，避免为一次判断引入循环变量）。
func anyTrue(bs []bool) bool {
	for _, b := range bs {
		if b {
			return true
		}
	}
	return false
}

// RepairToolPairing 对一组 OpenAI wire 消息做「孤儿 tool_call ↔ tool 结果」清理。
//
// ★ 3.11：导出供**其它域**复用（qoder / trae）。此前这两个清理函数是包内私有的，
// 只有 upstream.PrepareBody（cn/global 路径）能用 —— 于是 qoder 与 trae 的
// 出站请求**完全没有这层保护**。
//
// 实测证据（2026-10-24，qoder:dfmodel，带孤儿 tool 消息）：
//
//	{"role":"user","content":"hi"},
//	{"role":"tool","tool_call_id":"call_orphan","content":"orphan result"}
//
// → 上游 400：Messages with role 'tool' must be a response to a preceding
//
//	message with 'tool_calls'，并包成 provider_error 回给客户端。
//
// 而同样的消息走 cn/global（upstream.PrepareBody）会被 cleanupOrphanToolCalls
// 剔除，请求正常通过。**同一条会话历史，换个域就通/不通**，这就是缺失的证据。
//
// 为什么必须放在网关侧而不是怪客户端：
//
//	工具执行失败（参数非法/超时/工具不存在）时，客户端会把 assistant 的
//	tool_calls 持久化进会话历史，却写不回结果消息。这条坏历史随后被每次
//	请求原样重放 —— 上游对之后**每一条**消息都返 400，整条会话报废。
//	网关是最后一道防线（与 tool_pairing.go 文件头注释同一立场）。
//
// 顺序：先 repack 再 cleanup（与 PrepareBody 一致）——
// repack 把插在结果中间的非 tool 消息挪后，避免被 cleanup 误判为配对断裂。
//
// 入参出参都是 []any（OpenAI wire 形态）。无工具流量时零改动零分配。
func RepairToolPairing(messages []any) []any {
	if len(messages) == 0 {
		return messages
	}
	messages, _ = repackToolResultBlocks(messages)
	messages, _ = cleanupOrphanToolCalls(messages)
	return messages
}
