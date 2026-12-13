// ModelFmt.java — 模型参数的展示格式化（2.80）。
//
// 为什么抽出来：模型广场（卡片）与模型参数页（详情）都要把同一批字段渲染成人话
// （上下文 128K / 倍率 ×0.5 / 策略 轮询 …）。两处各写一份必然漂移 —— 用户会看到
// "卡片写 128K、详情页写 131072"这种不一致。收在这里，两处同源。
//
// 全部是纯函数（无状态、不碰 Context），便于单独核对。
package com.wb2hub.app.ui;

import com.wb2hub.app.net.Json;

import java.util.List;
import java.util.Map;

public final class ModelFmt {
    private ModelFmt() {}

    /** tokens 128000 → "128K"，1500000 → "1.5M"（选型扫读用）。 */
    public static String tokens(long n) {
        if (n >= 1000000) return trim(n / 1000000.0) + "M";
        if (n >= 1000) return trim(n / 1000.0) + "K";
        return Long.toString(n);
    }

    /**
     * rate 统一的倍率/积分展示。
     *
     * 两个域的字段名不同：Qoder 给 credit_rate（数值），cn/global 给 credits（字符串
     * 形如 "x0.5 credits"）。这里都归一成 "×0.5" / "免费" / ""（无该字段）。
     */
    public static String rate(Map<String, Object> m) {
        if (m.containsKey("credit_rate")) {
            double r = Json.dbl(m, "credit_rate", 0);
            return r <= 0 ? "免费" : "×" + trim(r);
        }
        // ★3.83：小浣熊/LobsterAI 的倍率字段。
        //
        // 后端 xhxModelEntries 发的是 billing_multiplier（标价）与
        // billing_effective_multiplier（优惠后实际扣费）。
        // 之前这里只认 credit_rate/credits，于是这两个域的卡片**没有倍率行**
        // —— 模型元数据明明取到了、后端也发了，纯粹是前端不认识字段名。
        //
        // 显示规则（有优惠时把两个数都给出，否则用户看不出 0.8 是"便宜了"）：
        //   billing_status == "discount" → "×0.8（原价×1·限时优惠）"
        //   否则                          → "×0.8"
        // ★3.85：LobsterAI 的倍率字段是 cost_multiplier。
        //
        // 后端 lobsterai.Model 的 json tag 就是 cost_multiplier（实测
        // deepseek-flash=0.05、kimi-k3.1-pro=0.88），但这里原先只认
        // billing_* 与 credit_rate，于是这个域的卡片**没有倍率行**。
        //
        // 显示成「×0.05」而不是「0.05 折」：与 billing_* 的写法保持一致，
        // 用户不用为不同域记两套口径。
        if (m.containsKey("cost_multiplier")) {
            double cm = Json.dbl(m, "cost_multiplier", 0);
            if (cm <= 0) return "";
            return "×" + trim(cm);
        }
        if (m.containsKey("billing_multiplier") || m.containsKey("billing_effective_multiplier")) {
            double base = Json.dbl(m, "billing_multiplier", 0);
            double eff = Json.dbl(m, "billing_effective_multiplier", 0);
            if (eff <= 0) eff = base;
            if (eff <= 0 && base <= 0) {
                // 两个都是 0/缺省：不明说"免费"——0 更可能是没取到
                return "";
            }
            String note = Json.str(m, "billing_note", "");
            String effS = "×" + trim(eff);
            if (base > 0 && eff > 0 && eff < base) {
                String tail = (note == null || note.trim().isEmpty()) ? "优惠" : note.trim();
                return effS + "（原价×" + trim(base) + "·" + tail + "）";
            }
            return effS;
        }
        String cr = Json.str(m, "credits", "");
        cr = cr == null ? "" : cr.trim();
        if (cr.isEmpty()) return "";
        return cr.replaceFirst("^[xX]", "").replaceAll("[ \\t]*credits?$", "").trim();
    }

    /**
     * cost 用倍率 × token 数估算“这次花了多少积分”（B2，2.86）。
     *
     * 为什么需要估算而不是读上游：
     *   上游只回 token 数，积分是事后在它后台扣的，API 不返回实时值。
     *   而用户想看的是“今天花了多少 / 还能用几天”，只能自己乘。
     *
     * 口径：
     *   credit_rate = 每 1000 token 消耗的积分（上游约定，与面板倍率同源）
     *   cost = totalTokens / 1000 × credit_rate
     *
     * @return 积分值；无法估算时返回 -1（调用方据此显示“—”而不是 0，
     *         因为 0 会被误读成“免费”）
     */
    public static double cost(Map<String, Object> m, long totalTokens) {
        if (totalTokens <= 0) return -1;
        double rate;
        if (m.containsKey("credit_rate")) {
            rate = Json.dbl(m, "credit_rate", 0);
        } else {
            // credits 字段形如 "x0.5 credits" —— 抠出数字
            String cr = Json.str(m, "credits", "");
            if (cr == null || cr.trim().isEmpty()) return -1;
            String num = cr.replaceFirst("^[xX]", "").replaceAll("[ \\t]*credits?$", "").trim();
            try {
                rate = Double.parseDouble(num);
            } catch (NumberFormatException e) {
                return -1;
            }
        }
        if (rate < 0) return -1;
        return totalTokens / 1000.0 * rate;
    }

    /** costText 把估算成本格式化成 “≈ 12.4 积分”；无法估算时返回空串。 */
    public static String costText(Map<String, Object> m, long totalTokens) {
        double c = cost(m, totalTokens);
        if (c < 0) return "";
        if (c == 0) return "免费";
        return "≈ " + trim(c) + " 积分";
    }

    /** strategy 路由策略代号 → 中文（与设置页同口径）。 */
    public static String strategy(String s) {
        if (s == null) return "轮询";
        switch (s) {
            case "random": return "随机";
            case "health": return "按域健康度";
            case "":       return "轮询";
            default:       return s;
        }
    }

    /**
     * value 把任意 JSON 值转成可读一行（详情页原始字段 / stats 兜底用）。
     *
     * list → 顿号连接；map → 紧凑 "k=v"；浮点 → 去掉多余 0；null → 空串。
     */
    public static String value(Object v) {
        if (v == null) return "";
        if (v instanceof List) {
            StringBuilder b = new StringBuilder();
            for (Object o : (List<?>) v) {
                if (b.length() > 0) b.append("、");
                b.append(value(o));
            }
            return b.toString();
        }
        if (v instanceof Map) {
            StringBuilder b = new StringBuilder();
            for (Map.Entry<?, ?> e : ((Map<?, ?>) v).entrySet()) {
                if (b.length() > 0) b.append("  ");
                b.append(e.getKey()).append('=').append(value(e.getValue()));
            }
            return b.toString();
        }
        if (v instanceof Double || v instanceof Float) return trim(((Number) v).doubleValue());
        return String.valueOf(v);
    }

    /** trim 去掉浮点尾部多余的 0（0.50 → 0.5，2.00 → 2）。 */
    public static String trim(double v) {
        if (v == Math.floor(v) && !Double.isInfinite(v)) return Long.toString((long) v);
        String s = String.format(java.util.Locale.US, "%.2f", v);
        while (s.contains(".") && s.endsWith("0")) s = s.substring(0, s.length() - 1);
        if (s.endsWith(".")) s = s.substring(0, s.length() - 1);
        return s;
    }
}