// GatewayApi.java — 本地网关的统一 HTTP 客户端。
//
// 设计取舍：
//
// 1) 全部方法**同步阻塞**，由调用方放到工作线程执行。Android 的网络层异步化
//    （AsyncTask 已废弃，回调/协程又要引依赖）在免 Gradle 直编链里没有干净选项，
//    统一「调用方开线程 + 回主线程刷 UI」反而是最可控的模型。
//
// 2) 密钥就地读取、绝不硬编码。密钥可能被 /admin/share/rotate 轮换，轮换后
//    旧值立即失效；因此每次请求都从 SharedPreferences 读当前值（内存缓存 + 变更
//    监听）。硬编码常量会在轮换后让整个面板 401，这是本类最关键的约束。
//
// 3) 错误统一为 ApiException（含 HTTP 码与上游 error.message），UI 层只需
//    展示 getMessage()，不必解析各端点不同的错误体。
//
// 4) 所有请求都打 127.0.0.1 —— 面板自己就是网关的本地客户端，
//    不经局域网地址，避免「手机连自己 WiFi IP 被防火墙拦」这类无谓故障。
package com.wb2hub.app.net;

import android.content.Context;
import android.content.SharedPreferences;

import java.io.ByteArrayOutputStream;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.net.URLEncoder;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;

public final class GatewayApi {

    /** 网关默认监听端口（与 GatewayService.PORT 一致）。 */
    public static final int DEFAULT_PORT = 7863;
    /** 首次安装时约定的本地密钥；轮换后以 SharedPreferences 里的值为准。 */
    public static final String DEFAULT_KEY = "wb2hub-local-key";
    private static final String PREFS = "wb2hub";
    private static final String PK_KEY = "api_key";
    private static final String PK_PORT = "port";

    private static final int CONNECT_TIMEOUT_MS = 4000;
    /** 读超时给足：签到/余额刷新会等上游，短超时会把正常请求误判成失败。 */
    private static final int READ_TIMEOUT_MS = 60000;

    /** ApiException 带 HTTP 状态码与上游错误文案。 */
    public static class ApiException extends Exception {
        public final int code;
        public final String body;

        public ApiException(int code, String message, String body) {
            super(message);
            this.code = code;
            this.body = body;
        }

        /** isAuthError 401/403：面板据此提示「密钥已轮换，请重新读取」。 */
        public boolean isAuthError() { return code == 401 || code == 403; }

        /** isNetwork：连不上（code=0），与「连上了但上游报错」语义完全不同。 */
        public boolean isNetwork() { return code == 0; }
    }

    private final Context app;
    private final SharedPreferences prefs;

    public GatewayApi(Context ctx) {
        this.app = ctx.getApplicationContext();
        this.prefs = app.getSharedPreferences(PREFS, Context.MODE_PRIVATE);
        if (!prefs.contains(PK_KEY)) {
            prefs.edit().putString(PK_KEY, DEFAULT_KEY).apply();
        }
        if (!prefs.contains(PK_PORT)) {
            prefs.edit().putInt(PK_PORT, DEFAULT_PORT).apply();
        }
    }

    // ── 配置存取 ────────────────────────────────────────────────────────────

    public String apiKey() {
        String k = prefs.getString(PK_KEY, DEFAULT_KEY);
        return k == null || k.isEmpty() ? DEFAULT_KEY : k;
    }

    /** setApiKey 在轮换成功后调用：立即生效，后续请求用新值。 */
    public void setApiKey(String key) {
        if (key == null || key.isEmpty()) return;
        prefs.edit().putString(PK_KEY, key).apply();
    }

    public int port() {
        return prefs.getInt(PK_PORT, DEFAULT_PORT);
    }

    public void setPort(int p) {
        if (p > 0 && p < 65536) prefs.edit().putInt(PK_PORT, p).apply();
    }

    public String baseUrl() {
        return "http://127.0.0.1:" + port();
    }

    // ── 观测端点 ────────────────────────────────────────────────────────────

    /** overview GET /admin/overview — 首页全部指标（一次请求拿全，省流量省电）。 */
    public Map<String, Object> overview() throws ApiException {
        return Json.obj(get("/admin/overview", null));
    }

    /**
     * healthz GET /healthz — 免鉴权存活探针。
     *
     * 用不到密钥，因此网关刚起来还没拿到密钥时也能判活。返回 null 表示不可达。
     */
    public Map<String, Object> healthz() {
        try {
            return Json.obj(get("/healthz", null));
        } catch (Exception e) {
            return null;
        }
    }

    /** accounts GET /admin/accounts?realm=&q= — 账号列表（服务端过滤）。 */
    public Map<String, Object> accounts(String realm, String query) throws ApiException {
        List<String> qp = new ArrayList<>();
        if (realm != null && !realm.isEmpty() && !"all".equals(realm)) {
            qp.add("realm=" + enc(realm));
        }
        if (query != null && !query.trim().isEmpty()) {
            qp.add("q=" + enc(query.trim()));
        }
        return Json.obj(get("/admin/accounts", qp.isEmpty() ? null : join(qp)));
    }

    /**
     * account GET /admin/accounts/{uid} — 单账号详情。
     *
     * 返回的是**外层响应**（含 account/label/realm/has_file），与列表里的账号对象
     * 结构不同。需要单个账号状态对象时用 accountStatus()。
     */
    public Map<String, Object> account(String uid) throws ApiException {
        return Json.obj(get("/admin/accounts/" + enc(uid), null));
    }

    /**
     * accountStatus 取单账号的状态对象（已从 {"account":{...}} 里解出）。
     *
     * 列表端点 /admin/accounts 返回的每个元素就是这个对象，因此这两个来源的字段
     * 结构一致，页面可共用同一套渲染逻辑。
     */
    public Map<String, Object> accountStatus(String uid) throws ApiException {
        Map<String, Object> resp = account(uid);
        Map<String, Object> st = Json.map(resp, "account");
        if (st == null) {
            throw new ApiException(0, "响应缺少 account 字段（网关版本可能不匹配）", "");
        }
        return st;
    }

    /** logs GET /admin/logs?since=&ch=&limit= — 增量日志（面板 2s 轮询）。 */
    public Map<String, Object> logs(int since, String ch, int limit) throws ApiException {
        List<String> qp = new ArrayList<>();
        qp.add("since=" + since);
        if (ch != null && !ch.isEmpty() && !"all".equals(ch)) qp.add("ch=" + enc(ch));
        if (limit > 0) qp.add("limit=" + limit);
        return Json.obj(get("/admin/logs", join(qp)));
    }

    /** config GET /admin/config — 面板可见配置（密钥已掩码）。 */
    public Map<String, Object> config() throws ApiException {
        return Json.obj(get("/admin/config", null));
    }

    /** configSave POST /admin/config — 白名单合并保存。 */
    public Map<String, Object> configSave(String jsonBody) throws ApiException {
        return Json.obj(post("/admin/config", jsonBody));
    }

    /** shareStatus GET /admin/share/status — 局域网直连地址与端口。 */
    public Map<String, Object> shareStatus() throws ApiException {
        return Json.obj(get("/admin/share/status", null));
    }

    // ── 运维操作 ────────────────────────────────────────────────────────────

    /** shareRotate POST /admin/share/rotate — 轮换密钥；成功后自动记住新值。 */
    public Map<String, Object> shareRotate() throws ApiException {
        Map<String, Object> r = Json.obj(post("/admin/share/rotate", "{}"));
        String nk = Json.str(r, "api_key", "");
        if (!nk.isEmpty()) setApiKey(nk);
        return r;
    }

    /** gatewayRestart POST /admin/gateway/restart — 重启网关进程（约 3s 恢复）。 */
    public Map<String, Object> gatewayRestart() throws ApiException {
        return Json.obj(post("/admin/gateway/restart", "{}"));
    }

    /** jobStart POST /admin/jobs/{kind} — 触发批量任务，立即返回 job_id。 */
    public Map<String, Object> jobStart(String kind) throws ApiException {
        return Json.obj(post("/admin/jobs/" + enc(kind), "{}"));
    }

    /**
     * jobGet GET /admin/jobs/{id} — 轮询任务进度。
     *
     * 任务运行中面板可能被切到后台，回来时拿到的仍是同一 job_id 的记录，
     * 因此这里的 404 只可能来自「任务被挤出注册表」，UI 需按失败处理而非崩溃。
     */
    public Map<String, Object> jobGet(String id) throws ApiException {
        return Json.obj(get("/admin/jobs/" + enc(id), null));
    }

    /** jobList GET /admin/jobs — 任务历史 + 可用任务种类。 */
    public Map<String, Object> jobList() throws ApiException {
        return Json.obj(get("/admin/jobs", null));
    }

    /** accountCheckin POST /admin/accounts/{uid}/checkin — 单号签到 + 余额解冻。 */
    public Map<String, Object> accountCheckin(String uid) throws ApiException {
        return Json.obj(post("/admin/accounts/" + enc(uid) + "/checkin", "{}"));
    }

    /** accountBalance POST /admin/accounts/{uid}/balance — 纯余额刷新。 */
    public Map<String, Object> accountBalance(String uid) throws ApiException {
        return Json.obj(post("/admin/accounts/" + enc(uid) + "/balance", "{}"));
    }

    /** accountKeepalive POST /admin/accounts/{uid}/keepalive — token 保活。 */
    public Map<String, Object> accountKeepalive(String uid) throws ApiException {
        return Json.obj(post("/admin/accounts/" + enc(uid) + "/keepalive", "{}"));
    }

    public Map<String, Object> accountEnable(String uid) throws ApiException {
        return Json.obj(post("/admin/accounts/" + enc(uid) + "/enable", "{}"));
    }

    public Map<String, Object> accountDisable(String uid, String reason) throws ApiException {
        return Json.obj(post("/admin/accounts/" + enc(uid) + "/disable",
            Json.object(Json.kv("reason", reason == null ? "panel" : reason))));
    }

    public Map<String, Object> accountRevive(String uid) throws ApiException {
        return Json.obj(post("/admin/accounts/" + enc(uid) + "/revive", "{}"));
    }

    /**
     * accountClearCooling POST /admin/accounts/{uid}/clear-cooling — 手动清除该账号的
     * 冷却 + 连败降权（2.25）。
     *
     * 为什么需要它：面板上"冷却类型 degrade / 原因 consecutive failures / 冷却 9 分 xx 秒"
     * 这种状态**清不掉** —— 降权不属冷却域，revive 只管 disabled。用户只能干等 10 分钟。
     * 而降权成因常是一次性网络故障（切网/断网 → DNS 全超时），与账号健康无关。
     */
    public Map<String, Object> accountClearCooling(String uid) throws ApiException {
        return Json.obj(post("/admin/accounts/" + enc(uid) + "/clear-cooling", "{}"));
    }

    /**
     * accountsClearCooling POST /admin/accounts/clear-cooling — 一键清除**全部账号**的
     * 冷却 + 连败降权（2.25）。
     *
     * 对应"大面积同时中招"：切网会让池里多个号在同一分钟内被喂满连败降权，
     * 面板上一排倒计时，逐个点太慢。
     */
    public Map<String, Object> accountsClearCooling() throws ApiException {
        return Json.obj(post("/admin/accounts/clear-cooling", "{}"));
    }

    /** accountRemove POST /admin/accounts/{uid}/remove — 出池 + 删除凭证文件。 */
    public Map<String, Object> accountRemove(String uid) throws ApiException {
        return Json.obj(post("/admin/accounts/" + enc(uid) + "/remove", "{}"));
    }

    // ── 凭证导出 / 导入（换机、重装场景的账号搬运）──────────────────────────

    /**
     * accountExport 取单账号的导出 JSON **原文**（GET /admin/accounts/{uid}/export）。
     *
     * 返回原始字符串而不是解析后的 Map：导出物的用途就是「原样复制走」，
     * 经 Json.obj 再 json 回去会丢掉字段顺序与缩进（用户会拿它跟另一份文件 diff），
     * 还可能因为数字解析成 double 把 expiresAt 变成 1.9E9。
     *
     * ⚠️ 返回内容含 accessToken / refreshToken 明文 —— 等同于账号密码。
     * 只应写进剪贴板或让用户保存，绝不能回显到日志 / 错误信息里。
     */
    public String accountExportRaw(String uid) throws ApiException {
        return get("/admin/accounts/" + enc(uid) + "/export", null);
    }

    /**
     * accountsExportAllRaw 取全部账号的导出 JSON 原文（GET /admin/accounts/export）。
     *
     * 与 accountExportRaw 同一理由返回原文。换机场景的推荐路径：一次导出全部、
     * 存进备忘录，再在新机上一次导入。
     */
    public String accountsExportAllRaw() throws ApiException {
        return get("/admin/accounts/export", null);
    }

    /**
     * accountsImport POST /admin/accounts/import — 导入凭证 JSON（单条或 {"accounts":[...]}）。
     *
     * body 原样转发：服务端已兼容「单条 / 裸数组 / 包装对象」三种形态，
     * 客户端不做任何预处理（预处理反而会引入"我这样拼能不能过"的额外失败面）。
     *
     * 返回体含 total / saved / failed / results，UI 按 saved 与 failed 提示结果。
     */
    public Map<String, Object> accountsImport(String jsonBody) throws ApiException {
        return Json.obj(post("/admin/accounts/import", jsonBody));
    }

    // ── 登录向导 ────────────────────────────────────────────────────────────

    /** loginStart POST /admin/login/start {realm} — cn/global 域 OAuth。 */
    public Map<String, Object> loginStart(String realm) throws ApiException {
        return Json.obj(post("/admin/login/start",
            Json.object(Json.kv("realm", "global".equals(realm) ? "global" : "cn"))));
    }

    /** loginPoll GET /admin/login/poll?state= — 完成时落盘凭证并进池。 */
    public Map<String, Object> loginPoll(String state) throws ApiException {
        return Json.obj(get("/admin/login/poll", "state=" + enc(state)));
    }

    /** loginStatus GET /admin/login/status — 最近一次登录结果。 */
    public Map<String, Object> loginStatus() throws ApiException {
        return Json.obj(get("/admin/login/status", null));
    }

    /** codeartsLoginStart POST /admin/codearts/login/start — 华为云 OAuth。 */
    public Map<String, Object> codeartsLoginStart() throws ApiException {
        return Json.obj(post("/admin/codearts/login/start", "{}"));
    }

    /** codeartsLoginStatus GET /admin/codearts/login/status。 */
    public Map<String, Object> codeartsLoginStatus() throws ApiException {
        return Json.obj(get("/admin/codearts/login/status", null));
    }

    /** traeLoginStart POST /admin/login/trae/start — Trae（字节）本地回调 OAuth。 */
    public Map<String, Object> traeLoginStart() throws ApiException {
        return Json.obj(post("/admin/login/trae/start", "{}"));
    }

    /** traeLoginPoll GET /admin/login/trae/poll — 查 Trae 登录结果（state=success 时含 uid/nickname）。 */
    public Map<String, Object> traeLoginPoll() throws ApiException {
        return Json.obj(get("/admin/login/trae/poll", null));
    }

    /** traeLoginCancel POST /admin/login/trae/cancel — 放弃当前 Trae 登录流程（释放回调端口）。 */
    public Map<String, Object> traeLoginCancel() throws ApiException {
        return Json.obj(post("/admin/login/trae/cancel", "{}"));
    }

    /**
     * qoderLoginStart POST /admin/login/qoder/start {realm} — Qoder 设备码 PKCE 登录。
     *
     * ★ 与 trae 的形态差异：Qoder 是**设备码轮询**（无本地回调端口），
     * 也不占 18080。故不需要 cancel（无端口要释放），流程更简单。
     */
    public Map<String, Object> qoderLoginStart(String realm) throws ApiException {
        return Json.obj(post("/admin/login/qoder/start",
            Json.object(Json.kv("realm", "intl".equals(realm) ? "intl" : "cn"))));
    }

    /** qoderLoginPoll GET /admin/login/qoder/poll?nonce= — 查 Qoder 登录结果（done=true 时含 uid/nickname）。 */
    public Map<String, Object> qoderLoginPoll(String nonce) throws ApiException {
        return Json.obj(get("/admin/login/qoder/poll", "nonce=" + enc(nonce)));
    }

    /** qoderLoginStatus GET /admin/login/qoder/status — 最近一次 Qoder 登录结果。 */
    public Map<String, Object> qoderLoginStatus() throws ApiException {
        return Json.obj(get("/admin/login/qoder/status", null));
    }

    /**
     * minimaxLoginStart POST /admin/login/minimax/start {realm} — MiniMax 设备码 PKCE 登录。
     *
     * 与 qoder 同型（设备码 + 轮询），但登录成功后服务端会额外做两件事：
     * 问回 realUserID、探出默认 agent —— 缺任一项落盘的凭证都不可用。
     */
    public Map<String, Object> minimaxLoginStart(String realm) throws ApiException {
        return Json.obj(post("/admin/login/minimax/start",
            Json.object(Json.kv("realm", "intl".equals(realm) ? "intl" : "cn"))));
    }

    /** minimaxLoginPoll GET /admin/login/minimax/poll?nonce= — 查 MiniMax 登录结果。 */
    public Map<String, Object> minimaxLoginPoll(String nonce) throws ApiException {
        return Json.obj(get("/admin/login/minimax/poll", "nonce=" + enc(nonce)));
    }

    /**
     * imagesTokens GET /admin/images/tokens — 图片上游（ChatGPT 网页版）的 token 池。
     *
     * 这一层是网关代出去的：上游进程在 App 自己的 UID 下，只有同 UID 的网关能访问
     * 它的 127.0.0.1 端口（Android 的 per-UID loopback 隔离）。
     */
    public Map<String, Object> imagesTokens() throws ApiException {
        return Json.obj(get("/admin/images/tokens", null));
    }

    /** imagesTokenAdd POST /admin/images/tokens {token,note} — 加一个 ChatGPT accessToken。 */
    public Map<String, Object> imagesTokenAdd(String token, String note) throws ApiException {
        return Json.obj(post("/admin/images/tokens", Json.object(
            Json.kv("token", token),
            Json.kv("note", note == null ? "" : note))));
    }

    /** imagesTokenDelete DELETE /admin/images/tokens {token} — 删一个 token。 */
    public Map<String, Object> imagesTokenDelete(String token) throws ApiException {
        return Json.obj(delete("/admin/images/tokens", Json.object(Json.kv("token", token))));
    }

    /**
     * monkeycodeImport POST /admin/monkeycode/import — 用浏览器 Cookie 导入 MonkeyCode 账号。
     *
     * 为什么这个域是 Cookie 而不是 OAuth：它的会话是服务端 Redis session，没有设备码
     * 也没有回调；服务端落盘前会先打一次 /users/status 验 Cookie，无效直接拒收
     * （不会把坏号塞进池子）。
     *
     * email/password 可选：只用于 Cookie 过期后走 password-login + PoW 自动换新会话。
     */
    public Map<String, Object> monkeycodeImport(String base, String cookie, String email, String password)
        throws ApiException {
        return Json.obj(post("/admin/monkeycode/import", Json.object(
            Json.kv("base", "intl".equals(base) ? "intl" : "cn"),
            Json.kv("cookie", cookie),
            Json.kv("email", email == null ? "" : email),
            Json.kv("password", password == null ? "" : password))));
    }

    /**
     * xhxImport POST /admin/xiaohuanxiong/import — 用 token 导入小浣熊账号（3.77）。
     *
     * 这个域没有 OAuth：认证就是网页会话里的 JWT（Cookie xhx_token）。
     * 服务端落盘前会先打 /auth/v1/user_info 验它，无效直接拒收。
     *
     * refresh 留空时服务端会把 token 本身当 refresh 用（实测两者是同一个 JWT）。
     */
    public Map<String, Object> xhxImport(String token, String refresh) throws ApiException {
        return Json.obj(post("/admin/xiaohuanxiong/import", Json.object(
            Json.kv("token", token == null ? "" : token),
            Json.kv("refresh_token", refresh == null ? "" : refresh))));
    }

    /**
     * lobImport POST /admin/lobsterai/import — 用 token 导入 LobsterAI 账号（3.77）。
     *
     * ★续期要五个归因字段（refresh_token / first_keyfrom / latest_keyfrom /
     * uuid / user_id）。只贴 token 也能用，但到期必须重新导入。
     * 服务端会返回 can_refresh 告知是否具备自动续期能力。
     */
    public Map<String, Object> lobImport(String token, String refresh,
                                         String uuid, String first, String latest)
        throws ApiException {
        return Json.obj(post("/admin/lobsterai/import", Json.object(
            Json.kv("token", token == null ? "" : token),
            Json.kv("refresh_token", refresh == null ? "" : refresh),
            Json.kv("uuid", uuid == null ? "" : uuid),
            Json.kv("first_keyfrom", first == null ? "" : first),
            Json.kv("latest_keyfrom", latest == null ? "" : latest))));
    }

    /** minimaxLoginStatus GET /admin/login/minimax/status — 最近一次 MiniMax 登录结果。 */
    public Map<String, Object> minimaxLoginStatus() throws ApiException {
        return Json.obj(get("/admin/login/minimax/status", null));
    }

    /** codeartsModels GET /admin/codearts/models — 上游内置模型列表。 */
    public Map<String, Object> codeartsModels() throws ApiException {
        return Json.obj(get("/admin/codearts/models", null));
    }

    /**
     * codeartsImport POST /admin/codearts/import — 手工导入 AK/SK 凭据。
     *
     * 为什么要有这条：CodeArts 的 OAuth 是本地回调设计，而华为云门户在**手机
     * 浏览器里根本渲染不出来**（真机实测：页面永远停在"登录中…"），用户拿不到
     * code，回调端口一直空等。华为云控制台的「访问密钥」本身就能签发 AK/SK，
     * 所以给用户一条不经浏览器的路。
     *
     * ⚠️ 返回值**不含** SK/ST（服务端刻意不回显）。调用方拿到后只需展示 uid 与
     * 提示文案即可，绝不要试图回拼请求体。
     */
    public Map<String, Object> codeartsImport(String ak, String sk, String st, String userName)
            throws ApiException {
        StringBuilder b = new StringBuilder();
        b.append(Json.raw("access_key_id", quote(ak)));
        b.append(',').append(Json.raw("secret_access_key", quote(sk)));
        b.append(',').append(Json.raw("security_token", quote(st)));
        if (userName != null && !userName.trim().isEmpty()) {
            b.append(',').append(Json.raw("user_name", quote(userName.trim())));
        }
        return Json.obj(post("/admin/codearts/import", "{" + b + "}"));
    }

    // ── 调试（OpenAI 兼容）──────────────────────────────────────────────────

    /**
     * chat POST /v1/chat/completions — 面板调试用的非流式调用。
     *
     * 显式关掉 stream：流式解析在面板里需要处理 SSE 分帧，而调试页的诉求是
     * 「确认这条链路通不通、返回什么」，非流式响应更易读且实现更少出错。
     */
    public Map<String, Object> chat(String model, String prompt, double temperature,
                                    int maxTokens) throws ApiException {
        return chatEx(model, "", prompt, temperature, maxTokens);
    }

    /**
     * chatEx POST /v1/chat/completions，带 system 提示词（2.62 Playground 增强）。
     *
     * system 非空时作为 messages[0] 的 system 角色前置 —— 这是调试页最常缺的能力
     * （对比不同 system 下的输出）。maxTokens&gt;0 时下发 max_tokens，否则用服务端默认。
     */
    public Map<String, Object> chatEx(String model, String system, String prompt,
                                      double temperature, int maxTokens) throws ApiException {
        StringBuilder msgs = new StringBuilder();
        msgs.append('[');
        boolean first = true;
        if (system != null && !system.trim().isEmpty()) {
            msgs.append(Json.object(Json.kv("role", "system"),
                Json.kv("content", system.trim())));
            first = false;
        }
        if (!first) msgs.append(',');
        msgs.append(Json.object(Json.kv("role", "user"), Json.kv("content", prompt)));
        msgs.append(']');
        return postChat(model, msgs.toString(), temperature, maxTokens);
    }

    /**
     * chatMulti POST /v1/chat/completions，带**完整多轮对话**（2.67，Playground 增强）。
     *
     * 与 chatEx 的差别：messages 由调用方给全（含历史轮次 + 角色），
     * 这样调试页能像真实对话一样来回追问，而不是每轮都从零开始。
     *
     * @param turns 轮次列表，每项 {role, content}；role ∈ system/user/assistant。
     */
    public Map<String, Object> chatMulti(String model, List<Map<String, String>> turns,
                                         double temperature, int maxTokens) throws ApiException {
        StringBuilder msgs = new StringBuilder("[");
        boolean first = true;
        for (Map<String, String> t : turns) {
            if (t == null) continue;
            String role = t.get("role");
            String content = t.get("content");
            if (role == null || content == null) continue;
            if (!first) msgs.append(',');
            msgs.append(Json.object(Json.kv("role", role), Json.kv("content", content)));
            first = false;
        }
        msgs.append(']');
        return postChat(model, msgs.toString(), temperature, maxTokens);
    }

    /** postChat 组装并发起一次非流式对话请求（chatEx/chatMulti 共用）。 */
    private Map<String, Object> postChat(String model, String messagesJson,
                                         double temperature, int maxTokens) throws ApiException {
        StringBuilder b = new StringBuilder();
        b.append(Json.raw("model", quote(model)));
        b.append(',').append(Json.raw("messages", messagesJson));
        b.append(',').append(Json.raw("stream", "false"));
        b.append(',').append(Json.raw("temperature", trimNum(temperature)));
        if (maxTokens > 0) {
            b.append(',').append(Json.raw("max_tokens", Integer.toString(maxTokens)));
        }
        return Json.obj(post("/v1/chat/completions", "{" + b + "}"));
    }

    /** models GET /v1/models — 网关对外暴露的模型清单。 */
    public Map<String, Object> models() throws ApiException {
        return Json.obj(get("/v1/models", null));
    }

    // ── 多 API Key（2.67）──────────────────────────────────────────────────

    /** stats GET /v1/stats — 网关内部统计（请求数/错误率等）。 */
    public Map<String, Object> stats() throws ApiException {
        return Json.obj(get("/v1/stats", null));
    }

    // ── HTTP 底座 ──────────────────────────────────────────────────────────

    public String get(String path, String query) throws ApiException {
        return request("GET", path, query, null);
    }

    public String post(String path, String jsonBody) throws ApiException {
        return request("POST", path, null, jsonBody);
    }

    /** delete DELETE 带 JSON body（图片上游的 token 删除用这个）。 */
    public String delete(String path, String jsonBody) throws ApiException {
        return request("DELETE", path, null, jsonBody);
    }

    /**
     * request 发一次请求并返回响应体文本。
     *
     * 非 2xx 一律抛 ApiException：调用方不必在每处重复写状态码判断，
     * 上游的 {"error":{"message":...}} 会被提取成人话，直接可展示。
     */
    private String request(String method, String path, String query, String body)
            throws ApiException {
        String url = baseUrl() + path + (query == null || query.isEmpty() ? "" : "?" + query);
        HttpURLConnection conn = null;
        try {
            conn = (HttpURLConnection) new URL(url).openConnection();
            conn.setRequestMethod(method);
            conn.setConnectTimeout(CONNECT_TIMEOUT_MS);
            conn.setReadTimeout(READ_TIMEOUT_MS);
            conn.setRequestProperty("Authorization", "Bearer " + apiKey());
            conn.setRequestProperty("Accept", "application/json");
            if (body != null) {
                conn.setDoOutput(true);
                conn.setRequestProperty("Content-Type", "application/json; charset=utf-8");
                byte[] raw = body.getBytes(StandardCharsets.UTF_8);
                conn.setFixedLengthStreamingMode(raw.length);
                OutputStream os = conn.getOutputStream();
                os.write(raw);
                os.flush();
                os.close();
            }
            int code = conn.getResponseCode();
            String text = read(code < 400 ? conn.getInputStream() : conn.getErrorStream());
            if (code >= 400) {
                throw new ApiException(code, errorMessage(code, text), text);
            }
            return text;
        } catch (ApiException e) {
            throw e;
        } catch (Exception e) {
            // 连不上（网关没起 / 端口被占）与请求超时都归到这里：code=0 标记为网络错误。
            String msg = e.getMessage();
            throw new ApiException(0, "无法连接本地网关（" + url + "）："
                + (msg == null ? e.getClass().getSimpleName() : msg), "");
        } finally {
            if (conn != null) conn.disconnect();
        }
    }

    /** errorMessage 从 OpenAI 风格错误体里取 message，取不到则用状态码兜底文案。 */
    private String errorMessage(int code, String text) {
        try {
            Map<String, Object> m = Json.obj(text);
            Map<String, Object> err = Json.map(m, "error");
            String msg = Json.str(err, "message", "");
            if (!msg.isEmpty()) return msg;
            String s = Json.str(m, "message", "");
            if (!s.isEmpty()) return s;
        } catch (Exception ignored) {
            // 非 JSON 错误体（网关未启动时的空响应 / 代理插页）走下面的兜底
        }
        if (code == 401 || code == 403) {
            return "鉴权失败（HTTP " + code + "）：密钥可能已轮换，请到「设置」重新读取";
        }
        String trimmed = text == null ? "" : text.trim();
        if (trimmed.length() > 200) trimmed = trimmed.substring(0, 200) + "…";
        return trimmed.isEmpty() ? ("HTTP " + code) : ("HTTP " + code + "：" + trimmed);
    }

    private static String read(InputStream in) throws Exception {
        if (in == null) return "";
        ByteArrayOutputStream bo = new ByteArrayOutputStream();
        byte[] buf = new byte[8192];
        int n;
        while ((n = in.read(buf)) > 0) bo.write(buf, 0, n);
        in.close();
        return new String(bo.toByteArray(), StandardCharsets.UTF_8);
    }

    private static String enc(String s) {
        try {
            return URLEncoder.encode(s == null ? "" : s, "UTF-8");
        } catch (Exception e) {
            return "";
        }
    }

    private static String join(List<String> parts) {
        StringBuilder b = new StringBuilder();
        for (int i = 0; i < parts.size(); i++) {
            if (i > 0) b.append('&');
            b.append(parts.get(i));
        }
        return b.toString();
    }

    private static String quote(String s) {
        return "\"" + Json.esc(s == null ? "" : s) + "\"";
    }

    /**
     * healthcheck GET /admin/healthcheck — 一键体检（C5，2.86）。
     *
     * 返回 {overall, passed, warned, failed, items:[{key,title,status,detail,action}]}。
     * 需要鉴权（会暴露账号数与密钥状态）。
     */
    public Map<String, Object> healthcheck() throws ApiException {
        return Json.obj(get("/admin/healthcheck", null));
    }

    /** trimNum 去掉浮点尾巴（0.7 而非 0.7000000000000001）。 */
    private static String trimNum(double v) {
        if (v == Math.floor(v) && !Double.isInfinite(v)) {
            return Long.toString((long) v);
        }
        String s = String.format(java.util.Locale.US, "%.2f", v);
        while (s.endsWith("0")) s = s.substring(0, s.length() - 1);
        if (s.endsWith(".")) s = s.substring(0, s.length() - 1);
        return s;
    }
}
