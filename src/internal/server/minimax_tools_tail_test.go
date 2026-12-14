package server

import (
"strings"
"testing"
)

// TestMinimaxToolsTail 末尾提醒必须含工具名与输出格式。
func TestMinimaxToolsTail(t *testing.T) {
tools := []mcToolSpec{
{Name: "get_weather", Description: "查询天气"},
{Name: "search", Description: "搜索"},
}
tail := minimaxToolsTail(tools)
for _, want := range []string{"get_weather", "search", "tool_calls"} {
if !strings.Contains(tail, want) {
t.Errorf("tail 缺 %q: %s", want, tail)
}
}
}

// TestMinimaxToolsTailNoTools 无工具时不追加。
func TestMinimaxToolsTailNoTools(t *testing.T) {
if got := appendMinimaxToolsTail("abc", nil); got != "abc" {
t.Errorf("无工具时不该改写: %q", got)
}
}

// TestMinimaxToolsTailAppended 追加后原文仍在、提醒在末尾。
func TestMinimaxToolsTailAppended(t *testing.T) {
tools := []mcToolSpec{{Name: "get_weather"}}
got := appendMinimaxToolsTail("[user]原始问题", tools)
if !strings.HasPrefix(got, "[user]原始问题") {
t.Error("原文不在开头")
}
if !strings.Contains(got[len("[user]原始问题"):], "最后提醒") {
t.Error("提醒不在末尾")
}
}
