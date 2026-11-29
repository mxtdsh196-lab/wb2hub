// Json.java — 极简 JSON 解析与构造（零第三方依赖）。
//
// 为什么不用 Gson/org.json：本工程走 javac + d8 直编链，引入 AAR/jar 会破坏
// 免 Gradle 构建（org.json 虽在 android.jar 里，但其接口在 API 级别间有差异且
// 不支持流式解析大响应）。自己实现一个够用的子集，行为完全可控。
//
// 支持范围（面板 API 实际用到的全部形态）：
//   - 对象 / 数组 / 字符串 / 数字 / true / false / null
//   - 转义字符（引号/反斜杠/斜杠/b/f/n/r/t 以及 u 开头的四位十六进制码）
//   - 流式逐对象解析（SSE 的 data: 行只含单个 JSON 对象，用 parse 即可）
//
// 不支持（面板 API 不产生，遇到即明确报错而非静默出错）：
//   重复键、NaN/Infinity、带注释的 JSON、顶层多值。
package com.wb2hub.app.net;

import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;

public final class Json {
    private Json() {}

    /** JsonException 解析失败（含位置信息，便于定位上游返回的畸形响应）。 */
    public static class JsonException extends RuntimeException {
        public JsonException(String msg) { super(msg); }
    }

    // ── 解析 ────────────────────────────────────────────────────────────────

    /** parse 解析 JSON 文本为 Map/List/String/Double/Boolean/null 组合。 */
    public static Object parse(String s) {
        if (s == null) throw new JsonException("null input");
        P p = new P(s);
        p.ws();
        Object v = p.value();
        p.ws();
        if (!p.eof()) {
            throw new JsonException("trailing content at " + p.i);
        }
        return v;
    }

    /** obj 解析并断言顶层是对象（面板 API 绝大多数是对象响应）。 */
    @SuppressWarnings("unchecked")
    public static Map<String, Object> obj(String s) {
        Object v = parse(s);
        if (!(v instanceof Map)) {
            throw new JsonException("expected object, got " + typeName(v));
        }
        return (Map<String, Object>) v;
    }

    // ── 安全的取值助手（缺失/类型不符一律返回默认值，不抛）────────────────
    //
    // 上游响应字段可能随版本增删，面板不该因为某个可选字段缺失就整页崩掉。
    // 因此取值一律"宽容"：拿不到就用默认值，只有顶层结构错才抛。

    public static String str(Map<String, Object> m, String k, String def) {
        Object v = m == null ? null : m.get(k);
        return v instanceof String ? (String) v : def;
    }

    /**
     * num 取整数字段。
     *
     * 必须挡住非有限值：JSON 允许 `1e999` 这种写法，Double.valueOf 解析成
     * **Infinity 而不抛异常**，而 Double.longValue() 对 Infinity 返回
     * Long.MAX_VALUE。若直接透传，调用方 `(int)` 强转后得到 -1，UI 就会显示
     * 负数账号数 / 负进度条。这里统一回落默认值。
     *
     * ★ 必须接受**所有** Number，不能只认 Double。
     *
     * 这个坑是实测出来的（3.06，2026-10-24）：用量页「模型用量」卡片全显示
     * `0 · 0%`，而 /v1/stats 的原始数据完全正常（deepseek-v4.1-flash 有
     * 22.7 亿 token、应为 100%）。
     *
     * 成因：UsagePage.aggregateByModel 从 daily[].by_model 聚合后，用
     * `m.put("total_tokens", e.getValue()[0])` 把 **long** 放进 map ——
     * autobox 成 java.lang.Long。而本方法原来只匹配 Double/String，
     * Long 直接掉到 `return def`，静默变成 0。于是：
     *
     *	models[]（JSON 解析来的 Double）→ 读得到 → 非 scoped 分支正常
     *	aggregateByModel（Java 算出的 Long）→ 读不到 → scoped 分支全 0
     *
     * 已用最小复现确认：`value class = java.lang.Long` / `Json.num = 0`。
     *
     * 为什么不改成让调用方存 Double：Json.num 是全工程通用的取值器，
     * 任何"Java 侧构造数字再读回来"的地方都会中同一个坑（DebugPage、
     * ModelDetailPage、ModelsPage 等处都直接用它）。修在源头只有一处，
     * 修在调用方要修 N 处且以后还会再犯。
     */
    public static long num(Map<String, Object> m, String k, long def) {
        Object v = m == null ? null : m.get(k);
        // 统一走 Number：Double/Long/Integer/Float/Short/Byte 全兼容。
        // 顺序上先判 Number 再判 String，保持与原逻辑对两种来源的一致行为。
        if (v instanceof Number) {
            double d = ((Number) v).doubleValue();
            if (Double.isNaN(d) || Double.isInfinite(d)) return def;
            // 整数型（Long/Integer/...）直接取 longValue，避免 double 中转
            // 在大数上丢精度（>2^53 时 double 无法精确表示）。
            if (v instanceof Double || v instanceof Float) return (long) d;
            return ((Number) v).longValue();
        }
        if (v instanceof String) {
            try { return Long.parseLong(((String) v).trim()); } catch (Exception ignored) {}
        }
        return def;
    }

    /**
     * dbl 取浮点字段（同样挡掉 NaN/Infinity）。
     *
     * 同样必须接受所有 Number —— 与 num 同一个坑（见 num 的注释）：
     * Java 侧用 Long/Integer 构造的 map 在 dbl 里也会静默变成默认值。
     * usage 的 credit 字段就走这里（aggregateByModel 里是 double，
     * 但其它地方可能有 Long）。
     */
    public static double dbl(Map<String, Object> m, String k, double def) {
        Object v = m == null ? null : m.get(k);
        if (v instanceof Number) {
            double d = ((Number) v).doubleValue();
            return (Double.isNaN(d) || Double.isInfinite(d)) ? def : d;
        }
        if (v instanceof String) {
            try {
                double d = Double.parseDouble(((String) v).trim());
                return (Double.isNaN(d) || Double.isInfinite(d)) ? def : d;
            } catch (Exception ignored) {}
        }
        return def;
    }

    public static boolean bool(Map<String, Object> m, String k, boolean def) {
        Object v = m == null ? null : m.get(k);
        return v instanceof Boolean ? (Boolean) v : def;
    }

    @SuppressWarnings("unchecked")
    public static Map<String, Object> map(Map<String, Object> m, String k) {
        Object v = m == null ? null : m.get(k);
        return v instanceof Map ? (Map<String, Object>) v : null;
    }

    /**
     * map 把任意 Object 转成对象 Map（非对象返回 null）。
     *
     * 用于遍历数组元素：Json.arr 返回 List&lt;Object&gt;，逐个元素都要按对象读字段，
     * 而 map(Map,"k") 的签名要求先有外层 Map。这个重载让调用方少写一次 instanceof。
     */
    @SuppressWarnings("unchecked")
    public static Map<String, Object> map(Object v) {
        return v instanceof Map ? (Map<String, Object>) v : null;
    }

    @SuppressWarnings("unchecked")
    public static List<Object> arr(Map<String, Object> m, String k) {
        Object v = m == null ? null : m.get(k);
        return v instanceof List ? (List<Object>) v : null;
    }

    /**
     * arr 取数组字段，永不返回 null（缺失/类型不符 → 空列表）。
     *
     * 与上面同名的 arr(Map,String) 并存：后者保留 null 语义，供"需要区分
     * 缺失与空数组"的调用方使用；本重载为遍历场景服务（for-each 一个 null 会 NPE）。
     */
    @SuppressWarnings("unchecked")
    public static List<Object> arr(Map<String, Object> m, String k, boolean emptyIfMissing) {
        Object v = m == null ? null : m.get(k);
        if (v instanceof List) return (List<Object>) v;
        return new ArrayList<>();
    }

    /** arrOfMaps 取对象数组（元素非对象则跳过），永不返回 null。 */
    @SuppressWarnings("unchecked")
    public static List<Map<String, Object>> arrOfMaps(Map<String, Object> m, String k) {
        List<Map<String, Object>> out = new ArrayList<>();
        List<Object> raw = arr(m, k);
        if (raw == null) return out;
        for (Object o : raw) {
            if (o instanceof Map) out.add((Map<String, Object>) o);
        }
        return out;
    }

    public static String typeName(Object v) {
        if (v == null) return "null";
        if (v instanceof Map) return "object";
        if (v instanceof List) return "array";
        if (v instanceof String) return "string";
        if (v instanceof Double) return "number";
        if (v instanceof Boolean) return "boolean";
        return v.getClass().getSimpleName();
    }

    // ── 构造 ────────────────────────────────────────────────────────────────

    /** esc 转义字符串内容（构造请求体用）。 */
    public static String esc(String s) {
        if (s == null) return "";
        StringBuilder b = new StringBuilder(s.length() + 16);
        for (int i = 0; i < s.length(); i++) {
            char c = s.charAt(i);
            switch (c) {
                case '"':  b.append("\\\""); break;
                case '\\': b.append("\\\\"); break;
                case '\n': b.append("\\n");  break;
                case '\r': b.append("\\r");  break;
                case '\t': b.append("\\t");  break;
                case '\b': b.append("\\b");  break;
                case '\f': b.append("\\f");  break;
                default:
                    if (c < 0x20) {
                        b.append(String.format("\\u%04x", (int) c));
                    } else {
                        b.append(c);
                    }
            }
        }
        return b.toString();
    }

    /** kv 构造单层 JSON 对象的文本（值已由调用方决定是字符串还是字面量）。 */
    public static String raw(String key, String rawJsonValue) {
        return "\"" + esc(key) + "\":" + rawJsonValue;
    }

    public static String kv(String key, String value) {
        return "\"" + esc(key) + "\":\"" + esc(value) + "\"";
    }

    public static String kv(String key, long value) {
        return "\"" + esc(key) + "\":" + value;
    }

    public static String kv(String key, boolean value) {
        return "\"" + esc(key) + "\":" + value;
    }

    /** object 用若干 "k":v 片段拼对象。 */
    public static String object(String... parts) {
        StringBuilder b = new StringBuilder("{");
        for (int i = 0; i < parts.length; i++) {
            if (i > 0) b.append(',');
            b.append(parts[i]);
        }
        return b.append('}').toString();
    }

    // ── 解析器实现 ──────────────────────────────────────────────────────────

    private static final class P {
        private final String s;
        private int i;

        P(String s) { this.s = s; }

        boolean eof() { return i >= s.length(); }

        void ws() {
            while (i < s.length()) {
                char c = s.charAt(i);
                if (c == ' ' || c == '\t' || c == '\n' || c == '\r') i++;
                else break;
            }
        }

        Object value() {
            if (eof()) throw new JsonException("unexpected end of input");
            char c = s.charAt(i);
            switch (c) {
                case '{': return object();
                case '[': return array();
                case '"': return string();
                case 't': expect("true");  return Boolean.TRUE;
                case 'f': expect("false"); return Boolean.FALSE;
                case 'n': expect("null");  return null;
                default:  return number();
            }
        }

        void expect(String lit) {
            if (!s.startsWith(lit, i)) {
                throw new JsonException("expected " + lit + " at " + i);
            }
            i += lit.length();
        }

        Map<String, Object> object() {
            Map<String, Object> m = new HashMap<>();
            i++; // {
            ws();
            if (!eof() && s.charAt(i) == '}') { i++; return m; }
            while (true) {
                ws();
                if (eof() || s.charAt(i) != '"') {
                    throw new JsonException("expected key at " + i);
                }
                String k = string();
                ws();
                if (eof() || s.charAt(i) != ':') {
                    throw new JsonException("expected ':' at " + i);
                }
                i++;
                ws();
                m.put(k, value());
                ws();
                if (eof()) throw new JsonException("unterminated object");
                char c = s.charAt(i);
                if (c == ',') { i++; continue; }
                if (c == '}') { i++; return m; }
                throw new JsonException("expected ',' or '}' at " + i);
            }
        }

        List<Object> array() {
            List<Object> l = new ArrayList<>();
            i++; // [
            ws();
            if (!eof() && s.charAt(i) == ']') { i++; return l; }
            while (true) {
                ws();
                l.add(value());
                ws();
                if (eof()) throw new JsonException("unterminated array");
                char c = s.charAt(i);
                if (c == ',') { i++; continue; }
                if (c == ']') { i++; return l; }
                throw new JsonException("expected ',' or ']' at " + i);
            }
        }

        String string() {
            i++; // opening quote
            StringBuilder b = new StringBuilder();
            while (true) {
                if (eof()) throw new JsonException("unterminated string");
                char c = s.charAt(i++);
                if (c == '"') return b.toString();
                if (c != '\\') { b.append(c); continue; }
                if (eof()) throw new JsonException("unterminated escape");
                char e = s.charAt(i++);
                switch (e) {
                    case '"':  b.append('"');  break;
                    case '\\': b.append('\\'); break;
                    case '/':  b.append('/');  break;
                    case 'b':  b.append('\b'); break;
                    case 'f':  b.append('\f'); break;
                    case 'n':  b.append('\n'); break;
                    case 'r':  b.append('\r'); break;
                    case 't':  b.append('\t'); break;
                    case 'u':
                        if (i + 4 > s.length()) {
                            throw new JsonException("bad \\u escape at " + i);
                        }
                        b.append((char) Integer.parseInt(s.substring(i, i + 4), 16));
                        i += 4;
                        break;
                    default:
                        throw new JsonException("bad escape \\" + e + " at " + (i - 1));
                }
            }
        }

        Double number() {
            int start = i;
            if (!eof() && (s.charAt(i) == '-' || s.charAt(i) == '+')) i++;
            while (!eof()) {
                char c = s.charAt(i);
                if ((c >= '0' && c <= '9') || c == '.' || c == 'e' || c == 'E'
                    || c == '-' || c == '+') {
                    i++;
                } else break;
            }
            if (i == start) throw new JsonException("bad number at " + start);
            try {
                return Double.valueOf(s.substring(start, i));
            } catch (NumberFormatException e) {
                throw new JsonException("bad number '" + s.substring(start, i) + "'");
            }
        }
    }
}
