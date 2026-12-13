// LoginWizardActivity.java — 多平台登录向导（CodeBuddy / WorkBuddy / CodeArts / Trae）。
//
// 四种登录方式的差异很大，所以用「选平台 → 各自流程」的两段式：
//
//   cn / global（CodeBuddy / WorkBuddy）：设备码式 OAuth。
//     云端拿 authUrl → 唤起系统浏览器授权 → 面板轮询 /admin/login/poll 直到落盘。
//     轮询必须容忍"用户授权后浏览器不跳回"：本地回调端口由网关自己监听，
//     面板只依赖 poll 的结果，因此用户关掉浏览器也不影响。
//
//   codearts（华为云）：本地回调 OAuth / AK/SK 直录。
//     网关起一个 ≥10000 端口的本地回调服务器，浏览器授权后回调到它。
//     面板只显示进度并轮询 status。移动端门户渲染不出来，故首选 AK/SK 直录。
//
//   trae（字节）：本地回调 OAuth（固定 127.0.0.1:18080，端口独占）。
//     网关自起回调服务器接浏览器回调，回调里直接带凭证；
//     面板轮询 /admin/login/trae/poll（state: pending/success/failed）。
//
// 共同点：整个流程都可能在浏览器里停留很久，所以状态必须能在 Activity
// 被销毁/重建后恢复 —— 用 onSaveInstanceState 存 state 与开始时间。
package com.wb2hub.app;

import android.app.Activity;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.graphics.Typeface;
import android.os.Bundle;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

import com.wb2hub.app.net.GatewayApi;
import com.wb2hub.app.net.Json;
import com.wb2hub.app.ui.Design;
import com.wb2hub.app.ui.Dialog;
import com.wb2hub.app.ui.Ui;

import java.util.Map;

public class LoginWizardActivity extends Activity {

    private static final long POLL_MS = 2000;
    /** 登录超时（10 分钟）：超过即停轮询，避免无限打上游。 */
    private static final long TIMEOUT_MS = 10 * 60 * 1000;

    private GatewayApi api;
    private final android.os.Handler handler = new android.os.Handler();

    private LinearLayout platformRow;
    private LinearLayout flowBox;
    private TextView statusView;
    private TextView urlView;

    private String platform = "";        // "" | cn | global | codearts
    private String state = "";           // cn/global 的 OAuth state
    private String loginUrl = "";
    private long startedAt;
    private Runnable pollLoop;
    private boolean done;
    /**
     * startError 申请登录链接失败的原因。
     *
     * 有它才能在用户点「重新打开浏览器」时说清为什么点不动 —— 之前一律弹
     * 「还没有可用的登录链接」，用户看不出是网关没起、还是上游拒绝、还是请求还在路上。
     */
    private String startError = "";
    private TextView reopenBtn;
    private TextView copyBtn;

    // AK/SK 直录表单（CodeArts 浏览器授权在移动端不可用时的主要通路）
    private EditText akBox;
    private EditText skBox;
    private EditText stBox;
    private EditText nameBox;
    private TextView akHint;

    @Override
    protected void onCreate(Bundle b) {
        super.onCreate(b);
        api = new GatewayApi(this);

        if (b != null) {
            platform = b.getString("platform", "");
            state = b.getString("state", "");
            loginUrl = b.getString("loginUrl", "");
            startedAt = b.getLong("startedAt", 0);
            done = b.getBoolean("done", false);
        }

        ScrollView sv = new ScrollView(this);
        sv.setBackground(com.wb2hub.app.ui.Ui.pageBackground());
        sv.setClipToPadding(false);

        LinearLayout col = Ui.column(this);
        int p = Ui.dp(this, Design.PAD_PAGE);
        col.setPadding(p, Ui.dp(this, 28f), p, Ui.dp(this, 28f));

        col.addView(head());
        col.addView(Ui.gap(this, Design.GAP_LG));

        platformRow = Ui.column(this);
        col.addView(platformRow);
        col.addView(Ui.gap(this, Design.GAP));

        flowBox = Ui.column(this);
        col.addView(flowBox);

        sv.addView(col);
        setContentView(sv);

        renderPlatforms();
        if (platform.isEmpty()) {
            showIntro();
        } else if (done) {
            showDone("登录已完成");
        } else if ("codearts".equals(platform)) {
            // CodeArts 重建时回到选择页，而不是直接续上浏览器流程。
            //
            // 理由：这一步之后可能是"用户正在填 AK/SK 表单"（表单内容会随
            // onSaveInstanceState 恢复不了 —— 我们刻意不保存密钥），
            // 也可能是"浏览器授权轮询中"。无法区分，所以给一个中性的选择页：
            // 想继续浏览器流程的用户点一下即可，凭证（state/端口）仍在服务端活着。
            showCodeartsChoice();
        } else if ("trae".equals(platform)) {
            // Trae 重建时回到流程页并续上轮询：它的状态**全部在服务端**（回调服务器
            // 持有 pending），面板只需重新拉 poll —— 与 codearts 不同，这里没有
            // 本地表单内容会丢失，可直接续上，用户从浏览器切回来时体验更连贯。
            showFlow();
            statusView.setText("正在查询 Trae 登录状态…");
            startPoll(new Runnable() {
                @Override
                public void run() {
                    pollTrae();
                }
            });
        } else if ("qoder".equals(platform)) {
            // Qoder 重建时续上轮询：状态（nonce）在服务端会话表里活着，
            // 面板只需带 nonce 重新拉 poll。nonce 随 onSaveInstanceState 恢复。
            if (state.isEmpty()) {
                showQoderChoice();
            } else {
                showFlow();
                statusView.setText("正在查询 Qoder 登录状态…");
                startPoll(new Runnable() {
                    @Override
                    public void run() {
                        pollQoder();
                    }
                });
            }
        } else if ("minimax".equals(platform)) {
            // MiniMax 与 qoder 同型：nonce 在服务端会话表里活着，重建时带 nonce 续轮询。
            if (state.isEmpty()) {
                showMinimaxChoice();
            } else {
                showFlow();
                statusView.setText("正在查询 MiniMax 登录状态…");
                startPoll(new Runnable() {
                    @Override
                    public void run() {
                        pollMinimax();
                    }
                });
            }
        } else {
            showFlow();
        }
    }

    private View head() {
        LinearLayout row = Ui.row(this);
        TextView back = Ui.text(this, "‹ 返回", Design.FS_SMALL, Design.ACCENT());
        back.setPadding(0, Ui.dp(this, 6f), Ui.dp(this, 12f), Ui.dp(this, 6f));
        back.setOnClickListener(v -> finish());
        row.addView(back);
        row.addView(Ui.spacer(this));

        LinearLayout titles = Ui.column(this);
        titles.setGravity(Gravity.END);
        TextView t = Ui.title(this, "添加账号");
        TextView s = Ui.micro(this, "浏览器授权，账号自动进池");
        titles.addView(t);
        titles.addView(s);
        row.addView(titles);
        return row;
    }

    // ── 平台选择 ────────────────────────────────────────────────────────────

    private void renderPlatforms() {
        platformRow.removeAllViews();
        platformRow.addView(Ui.micro(this, "选择平台"));
        platformRow.addView(Ui.gap(this, Design.GAP_SM));

        platformRow.addView(platformCard("cn", "CodeBuddy（国内）",
            "copilot.tencent.com · 国内直连，签到/旅行等任务全支持", Design.REALM_CN()));
        platformRow.addView(Ui.gap(this, Design.GAP_SM));
        platformRow.addView(platformCard("global", "WorkBuddy（国际）",
            "workbuddy.ai · 国际版账号，与国内号同池共存", Design.REALM_GLOBAL()));
        platformRow.addView(Ui.gap(this, Design.GAP_SM));
        platformRow.addView(platformCard("codearts", "华为 CodeArts",
            "需 AK/SK 浏览器授权，使用 IAM OAuth + DPoP", Design.REALM_CODEARTS()));
        platformRow.addView(Ui.gap(this, Design.GAP_SM));
        platformRow.addView(platformCard("trae", "Trae（字节）",
            "trae.cn · 本地回调 OAuth，登录后自动落盘并进池", Design.REALM_TRAE()));
        platformRow.addView(Ui.gap(this, Design.GAP_SM));
        platformRow.addView(platformCard("qoder", "Qoder（阿里）",
            "qoder.com.cn / qoder.sh · 设备码授权，选国内或国际版", Design.REALM_QODER()));
        platformRow.addView(Ui.gap(this, Design.GAP_SM));
        platformRow.addView(platformCard("minimax", "MiniMax",
            "agent.minimax.cn / .io · 设备码授权，每日签到 400 积分", Design.REALM_MINIMAX()));
 platformRow.addView(Ui.gap(this, Design.GAP_SM));
platformRow.addView(platformCard("monkeycode", "MonkeyCode",
     "monkeycode-ai.com / .net · 粘贴浏览器 Cookie 即可，每日签到 100 积分",
     Design.REALM_MONKEYCODE()));
	platformRow.addView(Ui.gap(this, Design.GAP_SM));
	platformRow.addView(platformCard("xiaohuanxiong", "商汤小浣熊",
		"xiaohuanxiong.com · 粘贴 token 即可，每日签到 300 积分 + 双首登奖励",
		Design.REALM_XIAOHUANXIONG()));
	platformRow.addView(Ui.gap(this, Design.GAP_SM));
	platformRow.addView(platformCard("lobsterai", "LobsterAI（有道龙虾）",
		"lobsterai.youdao.com · 粘贴 token，可填续期字段实现自动续期",
		Design.REALM_LOBSTERAI()));
	}

    private View platformCard(final String key, String name, String desc, int accent) {
        LinearLayout card = Ui.row(this);
        card.setBackground(Ui.glass(this, 18f, false));
        card.setPadding(Ui.dp(this, 15f), Ui.dp(this, 14f), Ui.dp(this, 15f), Ui.dp(this, 14f));

        View bar = new View(this);
        bar.setBackground(Ui.solid(accent, Design.RADIUS_PILL, this));
        card.addView(bar, Ui.lp(Ui.dp(this, 3f), Ui.dp(this, 36f)));
        card.addView(Ui.gap(this, Design.GAP));

        LinearLayout texts = Ui.column(this);
        texts.addView(Ui.text(this, name, Design.FS_BODY, Design.TEXT_PRIMARY()));
        TextView d = Ui.micro(this, desc);
        d.setPadding(0, Ui.dp(this, 3f), 0, 0);
        texts.addView(d);
        card.addView(texts, Ui.lpw(1f));

        card.addView(Ui.text(this, "›", Design.FS_TITLE, Design.TEXT_TERTIARY()));
        card.setOnClickListener(v -> onPlatformPicked(key));
        return card;
    }

    private void onPlatformPicked(String key) {
        platform = key;
        done = false;
        state = "";
        loginUrl = "";
        startError = "";
        startedAt = System.currentTimeMillis();
        showFlow();
        if ("codearts".equals(key)) {
            // ★ CodeArts 先给选择页，不直接唤起浏览器。
            //
            // 原因见 codeartsIntro() 的说明：华为云门户在手机浏览器里渲染不出来，
            // 无脑唤起只会把用户丢进一个永远转圈的白页，而他还以为是自己网络的问题。
            // 先让他知道有 AK/SK 这条更稳的路，再决定走不走浏览器。
            showCodeartsChoice();
        } else if ("trae".equals(key)) {
            startTrae();
        } else if ("qoder".equals(key)) {
            // ★ Qoder 先给「国内 / 国际」选择页，不直接发起。
            //
            // 原因：Qoder 有双区域（qoder.com.cn / qoder.sh），两个区域的上游地址、
            // client 与签名域都不同。用户手上的账号属于哪个区域只有他自己知道 ——
            // 猜错会得到"参数无效/授权失败"，且症状与"账号问题"难区分。
            // 给一个明确的二选一，比让用户重试两次靠谱。
            showQoderChoice();
        } else if ("monkeycode".equals(key)) {
         // Cookie 域：没有设备码/回调，直接弹输入框（选站点 + 贴 Cookie）。
         showMonkeycodeImport();
		} else if ("xiaohuanxiong".equals(key)) {
			// 小浣熊：只贴一个 token（网页 Cookie 里的 xhx_token 直接能用）。
			showXhxImport();
		} else if ("lobsterai".equals(key)) {
			// LobsterAI：token 必填，续期字段可选（填了才能自动续期）。
			showLobImport();
		} else if ("minimax".equals(key)) {
            // ★ MiniMax 也是双区域（国内站 agent.minimax.cn / 国际站 agent.minimax.io），
            // 两套主机、两套账号体系。理由同 qoder：猜错区域的报错看起来像"账号有问题"，
            // 所以先让用户选，而不是替他猜。
            showMinimaxChoice();
        } else {
            startDeviceFlow(key);
        }
    }

    // ── 流程界面 ────────────────────────────────────────────────────────────

    private void showIntro() {
        flowBox.removeAllViews();
        LinearLayout card = Ui.card(this);
        card.addView(Ui.title(this, "怎么登录"));
        TextView b = Ui.text(this, "1. 选择上面的平台\n"
            + "2. 面板会唤起浏览器，在浏览器里完成授权\n"
            + "3. 授权成功后不用手动返回，面板会自动完成并提示账号已进池\n\n"
            + "如果浏览器没有自动打开，可以在本页复制链接手动访问。",
            Design.FS_SMALL, Design.TEXT_SECONDARY());
        b.setLineSpacing(Ui.dp(this, 4f), 1f);
        b.setPadding(0, Ui.dp(this, Design.GAP_SM), 0, 0);
        card.addView(b);
        flowBox.addView(card);
    }

    private void showFlow() {
        flowBox.removeAllViews();
        LinearLayout card = Ui.card(this);

        TextView label = Ui.text(this, "正在登录 " + platformLabel(), Design.FS_BODY,
            Design.TEXT_PRIMARY());
        label.setTypeface(Typeface.create(Typeface.DEFAULT, Typeface.BOLD));
        card.addView(label);

        statusView = Ui.text(this, "正在准备…", Design.FS_SMALL, Design.TEXT_SECONDARY());
        statusView.setPadding(0, Ui.dp(this, Design.GAP_SM), 0, Ui.dp(this, Design.GAP));
        card.addView(statusView);

        urlView = Ui.text(this, "", Design.FS_TINY, Design.ACCENT());
        urlView.setTypeface(Typeface.MONOSPACE);
        urlView.setTextIsSelectable(true);
        urlView.setVisibility(View.GONE);
        urlView.setBackground(Ui.solid(Design.FIELD_BG(), 12f, this));
        urlView.setPadding(Ui.dp(this, 12f), Ui.dp(this, 11f), Ui.dp(this, 12f), Ui.dp(this, 11f));
        card.addView(urlView);

        LinearLayout row = Ui.row(this);
        row.setPadding(0, Ui.dp(this, Design.GAP), 0, 0);

        // 两个按钮初始**禁用**：链接要等接口返回才有，在此之前点了只会得到一句
        // 没头没尾的「还没有可用的登录链接」。拿到链接后由 setLinkReady(true) 启用。
        TextView reopen = Ui.text(this, "重新打开浏览器", Design.FS_MICRO, Design.ACCENT());
        Ui.asGhostButton(this, reopen);
        reopen.setEnabled(false);
        reopen.setOnClickListener(v -> openBrowser());
        reopenBtn = reopen;
        row.addView(reopen);
        row.addView(Ui.gap(this, Design.GAP_SM));

        TextView copy = Ui.text(this, "复制链接", Design.FS_MICRO, Design.ACCENT());
        Ui.asGhostButton(this, copy);
        copy.setEnabled(false);
        copy.setOnClickListener(v -> copyUrl());
        copyBtn = copy;
        row.addView(copy);
        row.addView(Ui.spacer(this));

        TextView retry = Ui.text(this, "换个平台", Design.FS_MICRO, Design.TEXT_SECONDARY());
        retry.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_INPUT,
            Design.GLASS_STROKE(), Design.STROKE_HAIR, this));
        retry.setPadding(Ui.dp(this, 13f), Ui.dp(this, 10f), Ui.dp(this, 13f), Ui.dp(this, 10f));
        retry.setGravity(Gravity.CENTER);
        retry.setOnClickListener(v -> resetFlow());
        row.addView(retry);

        card.addView(row);
        setLinkReady(false);

        TextView tip = Ui.micro(this, "提示：浏览器里授权完成后可以继续停留在浏览器，"
            + "本页会自动检测到结果。若长时间无反应，点「复制链接」检查是否已过期。");
        tip.setLineSpacing(Ui.dp(this, 3f), 1f);
        tip.setPadding(0, Ui.dp(this, Design.GAP), 0, 0);
        card.addView(tip);

        flowBox.addView(card);
    }

    private void showDone(String message) {
        done = true;
        flowBox.removeAllViews();
        LinearLayout card = Ui.card(this);
        card.addView(Ui.title(this, "✓ " + message));
        TextView b = Ui.text(this, "账号已写入凭证目录并立即加入账号池，"
            + "现在就能在「账号」页看到它。", Design.FS_SMALL, Design.TEXT_SECONDARY());
        b.setPadding(0, Ui.dp(this, Design.GAP_SM), 0, Ui.dp(this, Design.GAP));
        card.addView(b);

        LinearLayout row = Ui.row(this);
        TextView addMore = Ui.text(this, "再添加一个", Design.FS_MICRO, Design.ACCENT());
        Ui.asGhostButton(this, addMore);
        addMore.setOnClickListener(v -> resetFlow());
        row.addView(addMore);
        row.addView(Ui.spacer(this));
        TextView finish = Ui.text(this, "完成", Design.FS_SMALL, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(this, finish);
        finish.setOnClickListener(v -> finish());
        row.addView(finish);
        card.addView(row);

        flowBox.addView(card);
        stopPoll();
    }

    private void showFailed(String message) {
        stopPoll();
        // statusView 可能为 null（用户已切到选择页 / AK 表单）——
        // 此时用 toast 兜底，不能让轮询回调因为空指针而崩掉。
        if (statusView != null) {
            statusView.setText(message);
        } else {
            toast(message);
        }
    }

    private void resetFlow() {
        stopPoll();
        // Trae 的回调服务器占着 18080：用户点「换个平台」= 放弃本次流程，
        // 应该主动 cancel 把端口还回去，而不是等服务端超时或下一次 start 顶掉。
        // 服务端的 cancel 是幂等的（无进行中流程时返回 ok），故无需判当前平台。
        if ("trae".equals(platform)) {
            Bg.run(this, "traeCancel", () -> api.traeLoginCancel(), (d, err) -> { });
        }
        platform = "";
        state = "";
        loginUrl = "";
        done = false;
        renderPlatforms();
        showIntro();
    }

    private String platformLabel() {
        switch (platform) {
            case "cn": return "CodeBuddy";
            case "global": return "WorkBuddy";
            case "codearts": return "华为 CodeArts";
            case "trae": return "Trae";
            case "qoder": return "Qoder";
            case "minimax": return "MiniMax";
			// 3.77：两个新域。虽然 default 也会返回键名（xiaohuanxiong /
			// lobsterai），但显示中文名更清楚。
			case "xiaohuanxiong": return "商汤小浣熊";
			case "lobsterai": return "LobsterAI";
			case "monkeycode": return "MonkeyCode";
			default: return platform;
        }
    }

    // ── minimax：设备码 PKCE 轮询（选区域 → start → poll）────────────────

    /**
     * showMonkeycodeImport 导入 MonkeyCode 账号。
     *
     * 这个域没有 OAuth / 设备码：认证就是浏览器会话 Cookie（服务端 Redis session）。
     * 所以只能让用户从浏览器复制 Cookie 贴进来。服务端落盘前会先打一次
     * /users/status 验它，无效直接拒收 —— 不会把坏号塞进池子。
     *
     * 为什么还要选站点：.com 与 .net 是**两套独立账号体系**（余额单位、模型清单都不同），
     * Cookie 不能跨站用，选错就 401。
     */
    /**
	 * showXhxImport 导入商汤小浣熊账号（3.77）。
	 *
	 * 这个域**没有** OAuth / 设备码可走：认证就是网页会话里的 JWT。
	 * 用户从浏览器 F12 → Application → Cookies → xhx_token 复制即可。
	 *
	 * 服务端落盘前会先打一次 /auth/v1/user_info 验它，无效直接拒收 ——
	 * 不会把坏号塞进池子（与 MonkeyCode 导入同一纪律）。
	 */
	private void showXhxImport() {
		LinearLayout box = Ui.column(this);
		box.setPadding(Ui.dp(this, 20f), Ui.dp(this, 8f), Ui.dp(this, 20f), 0);
		box.addView(Ui.micro(this, "token（浏览器 F12 → Cookies → xhx_token 的值）"));
		final EditText token = new EditText(this);
		token.setHint("eyJhbGciOiJIUzI1NiIs…");
		token.setTextSize(Design.FS_MICRO);
		token.setSingleLine(true);
		box.addView(token, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(this, 46f)));
		box.addView(Ui.gap(this, Design.GAP_SM));
		box.addView(Ui.micro(this, "可选：refresh_token（留空则用上面这个 token 续期）"));
		final EditText refresh = new EditText(this);
		refresh.setHint("留空即可");
		refresh.setTextSize(Design.FS_MICRO);
		refresh.setSingleLine(true);
		box.addView(refresh, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(this, 46f)));
		new android.app.AlertDialog.Builder(this)
			.setTitle("导入商汤小浣熊")
			.setView(box)
			.setPositiveButton("导入", (d, w) -> doXhxImport(
				token.getText().toString().trim(), refresh.getText().toString().trim()))
			.setNegativeButton("取消", null)
			.show();
	}

	/** doXhxImport 调服务端导入（服务端先验 token 再落盘）。 */
	private void doXhxImport(final String token, final String refresh) {
		if (token.isEmpty()) {
			toast("先贴 token");
			return;
		}
		showFlow();
		statusView.setText("正在验证 token 并导入…");
		Bg.run(this, "xhx-import",
			() -> api.xhxImport(token, refresh),
			(d, err) -> {
				if (err != null) {
					statusView.setText("导入失败：" + com.wb2hub.app.ui.DashboardPage.messageOf(err));
					return;
				}
				String nick = Json.str(d, "nickname", "");
				boolean sessionOk = Json.bool(d, "session_ok", false);
				statusView.setText("已导入：" + nick + "（" + Json.str(d, "realm", "") + "）"
					+ (sessionOk ? " · 会话已换" : ""));
				toast("导入成功");
			});
	}

	/**
	 * showLobImport 导入有道龙虾（LobsterAI）账号（3.77）。
	 *
	 * ★与其它域最大的不同：它有**五个续期归因字段**。
	 * 只贴 token 也能用，但到期后必须重新导入（不能自动续期）。
	 * 想自动续期，得从官方客户端配置里把 uuid / firstKeyfrom / latestKeyfrom
	 * 一起抄出来 —— 这三个是客户端生成的指纹，服务端据此判断"同一个安装"。
	 */
	private void showLobImport() {
		LinearLayout box = Ui.column(this);
		box.setPadding(Ui.dp(this, 20f), Ui.dp(this, 8f), Ui.dp(this, 20f), 0);
		box.addView(Ui.micro(this, "token（必填）"));
		final EditText token = new EditText(this);
		token.setHint("eyJhbGciOiJIUzI1NiIs…");
		token.setTextSize(Design.FS_MICRO);
		token.setSingleLine(true);
		box.addView(token, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(this, 46f)));
		box.addView(Ui.gap(this, Design.GAP_SM));
		box.addView(Ui.micro(this, "refresh_token（可选，自动续期用）"));
		final EditText refresh = new EditText(this);
		refresh.setTextSize(Design.FS_MICRO);
		refresh.setSingleLine(true);
		box.addView(refresh, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(this, 46f)));
		box.addView(Ui.gap(this, Design.GAP_SM));
		box.addView(Ui.micro(this, "uuid（可选，客户端配置里的 install id）"));
		final EditText uuid = new EditText(this);
		uuid.setTextSize(Design.FS_MICRO);
		uuid.setSingleLine(true);
		box.addView(uuid, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(this, 46f)));
		box.addView(Ui.gap(this, Design.GAP_SM));
		box.addView(Ui.micro(this, "firstKeyfrom（可选）"));
		final EditText first = new EditText(this);
		first.setTextSize(Design.FS_MICRO);
		first.setSingleLine(true);
		box.addView(first, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(this, 46f)));
		box.addView(Ui.gap(this, Design.GAP_SM));
		box.addView(Ui.micro(this, "latestKeyfrom（可选）"));
		final EditText latest = new EditText(this);
		latest.setTextSize(Design.FS_MICRO);
		latest.setSingleLine(true);
		box.addView(latest, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(this, 46f)));
		new android.app.AlertDialog.Builder(this)
			.setTitle("导入 LobsterAI")
			.setView(box)
			.setPositiveButton("导入", (d, w) -> doLobImport(
				token.getText().toString().trim(), refresh.getText().toString().trim(),
				uuid.getText().toString().trim(), first.getText().toString().trim(),
				latest.getText().toString().trim()))
			.setNegativeButton("取消", null)
			.show();
	}

	/** doLobImport 调服务端导入（服务端先拉模型目录验 token 再落盘）。 */
	private void doLobImport(final String token, final String refresh,
							 final String uuid, final String first, final String latest) {
		if (token.isEmpty()) {
			toast("先贴 token");
			return;
		}
		showFlow();
		statusView.setText("正在验证 token 并导入…");
		Bg.run(this, "lob-import",
			() -> api.lobImport(token, refresh, uuid, first, latest),
			(d, err) -> {
				if (err != null) {
					statusView.setText("导入失败：" + com.wb2hub.app.ui.DashboardPage.messageOf(err));
					return;
				}
				String nick = Json.str(d, "nickname", "");
				boolean canRefresh = Json.bool(d, "can_refresh", false);
				int models = (int) Json.num(d, "models", 0);
				statusView.setText("已导入：" + nick + " · " + models + " 个模型"
					+ (canRefresh ? " · 可自动续期" : " · ⚠ 不能自动续期"));
				toast("导入成功");
			});
	}

	private void showMonkeycodeImport() {
        final boolean[] intl = {false};

        LinearLayout box = Ui.column(this);
        box.setPadding(Ui.dp(this, 20f), Ui.dp(this, 8f), Ui.dp(this, 20f), 0);

        box.addView(Ui.micro(this, "站点（两站是独立账号，Cookie 不能混用）"));
        box.addView(Ui.gap(this, Design.GAP_SM));

        LinearLayout seg = Ui.row(this);
        final TextView[] chips = new TextView[2];
        chips[0] = Ui.text(this, "国内 .com", Design.FS_MICRO, Design.TEXT_ON_ACCENT());
        chips[0].setBackground(Ui.solid(Design.ACCENT(), Design.RADIUS_PILL, this));
        chips[1] = Ui.text(this, "国际 .net", Design.FS_MICRO, Design.TEXT_SECONDARY());
        chips[1].setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_PILL, this));
        for (int i = 0; i < 2; i++) {
            final int idx = i;
            chips[i].setPadding(Ui.dp(this, 14f), Ui.dp(this, 8f), Ui.dp(this, 14f), Ui.dp(this, 8f));
            chips[i].setGravity(Gravity.CENTER);
            chips[i].setOnClickListener(v -> {
                intl[0] = idx == 1;
                for (int j = 0; j < 2; j++) {
                    boolean on = j == idx;
                    chips[j].setTextColor(on ? Design.TEXT_ON_ACCENT() : Design.TEXT_SECONDARY());
                    chips[j].setBackground(Ui.solid(on ? Design.ACCENT() : Design.GLASS_FILL(),
                        Design.RADIUS_PILL, this));
                }
            });
            seg.addView(chips[i]);
            if (i == 0) seg.addView(Ui.gap(this, Design.GAP_SM));
        }
        box.addView(seg);
        box.addView(Ui.gap(this, Design.GAP));

        box.addView(Ui.micro(this, "Cookie（浏览器 F12 → Network → 任意请求的 Cookie）"));
        final EditText cookie = new EditText(this);
        cookie.setHint("monkeycode_ai_session=…");
        cookie.setTextSize(Design.FS_MICRO);
        cookie.setSingleLine(true);
        box.addView(cookie, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(this, 46f)));
        box.addView(Ui.gap(this, Design.GAP_SM));

        final EditText email = new EditText(this);
        email.setHint("可选：邮箱（Cookie 过期后自动续用）");
        email.setTextSize(Design.FS_MICRO);
        email.setSingleLine(true);
        box.addView(email, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(this, 46f)));

        final EditText pass = new EditText(this);
        pass.setHint("可选：密码");
        pass.setTextSize(Design.FS_MICRO);
        pass.setSingleLine(true);
        box.addView(pass, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(this, 46f)));

        new android.app.AlertDialog.Builder(this)
            .setTitle("导入 MonkeyCode")
            .setView(box)
            .setPositiveButton("导入", (d, w) -> doMonkeycodeImport(intl[0],
                cookie.getText().toString().trim(), email.getText().toString().trim(),
                pass.getText().toString()))
            .setNegativeButton("取消", null)
            .show();
    }

    /** doMonkeycodeImport 调服务端导入（服务端先验 Cookie 再落盘）。 */
    private void doMonkeycodeImport(final boolean intl, final String cookie,
                                    final String email, final String password) {
        if (cookie.isEmpty()) {
            toast("先贴 Cookie");
            return;
        }
        showFlow();
        statusView.setText("正在验证 Cookie 并导入…");
        Bg.run(this, "mk-import",
            () -> api.monkeycodeImport(intl ? "intl" : "cn", cookie, email, password),
            (d, err) -> {
                if (err != null) {
                    statusView.setText("导入失败：" + com.wb2hub.app.ui.DashboardPage.messageOf(err));
                    return;
                }
                String nick = Json.str(d, "nickname", "");
                statusView.setText("已导入：" + nick + "（" + Json.str(d, "realm", "") + "）");
                toast("导入成功");
            });
    }

    /**
     * showMinimaxChoice 让用户在「国内站」与「国际站」之间选一个区域再发起授权。
     *
     * 与 qoder 同型：MiniMax 也分国内（agent.minimax.cn）与国际（agent.minimax.io），
     * 两套主机、两套账号体系互相独立。选错会得到「授权失败/参数无效」，
     * 而这与"账号本身有问题"看起来一样，容易白折腾 —— 所以先分区域再发起。
     */
    private void showMinimaxChoice() {
        flowBox.removeAllViews();
        stopPoll();
        // 选择页上没有这些流程控件，置空以免别处误设（startMinimax 会按需重建）。
        statusView = null;
        reopenBtn = null;
        copyBtn = null;

        LinearLayout card = Ui.card(this);
        card.addView(Ui.title(this, "选择 MiniMax 区域"));
        TextView why = Ui.text(this,
            "MiniMax 分国内站与国际站，两套账号体系互相独立。\n\n"
                + "· 国内站：agent.minimax.cn（手机号注册，每日签到 400 积分）\n"
                + "· 国际站：agent.minimax.io\n\n"
                + "你平时在哪个站登录 MiniMax Code，就选哪个。",
            Design.FS_SMALL, Design.TEXT_SECONDARY());
        why.setLineSpacing(Ui.dp(this, 4f), 1f);
        why.setPadding(0, Ui.dp(this, Design.GAP_SM), 0, 0);
        card.addView(why);

        LinearLayout rowA = Ui.row(this);
        rowA.setPadding(0, Ui.dp(this, Design.GAP), 0, 0);
        TextView cn = Ui.text(this, "国内站（minimax.cn）", Design.FS_MICRO, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(this, cn);
        cn.setOnClickListener(v -> startMinimax("cn"));
        rowA.addView(cn);
        rowA.addView(Ui.spacer(this));
        TextView intl = Ui.text(this, "国际站（minimax.io）", Design.FS_MICRO, Design.ACCENT());
        Ui.asGhostButton(this, intl);
        intl.setOnClickListener(v -> startMinimax("intl"));
        rowA.addView(intl);
        card.addView(rowA);

        LinearLayout backRow = Ui.row(this);
        backRow.setPadding(0, Ui.dp(this, Design.GAP), 0, 0);
        TextView back = Ui.text(this, "‹ 换个平台", Design.FS_MICRO, Design.TEXT_SECONDARY());
        back.setOnClickListener(v -> resetFlow());
        backRow.addView(back);
        backRow.addView(Ui.spacer(this));
        card.addView(backRow);
        flowBox.addView(card);
    }

    /**
     * startMinimax 发起 MiniMax 设备码登录：POST /admin/login/minimax/start → 拿 login_url
     * → 唤起浏览器 → 轮询 /admin/login/minimax/poll（带 nonce）。
     *
     * ★ 服务端在 poll 成功时会额外做两件事（缺任一项凭证都不可用）：问回 realUserID、
     * 探出默认 agent。所以对面板而言拿到 done=true 就代表账号已经可用。
     */
    private void startMinimax(final String realm) {
        if (statusView == null || reopenBtn == null) {
            // 从选择页过来时流程控件还没建，先搭起来（否则后续 setText 会 NPE）。
            showFlow();
        }
        statusView.setText("正在向 MiniMax 申请授权链接…");
        Bg.run(this, "minimaxStart", () -> api.minimaxLoginStart(realm), (d, err) -> {
            if (err != null) {
                startError = com.wb2hub.app.ui.DashboardPage.messageOf(err);
                showFailed("申请失败：" + startError);
                return;
            }
            loginUrl = Json.str(d, "login_url", "");
            state = Json.str(d, "nonce", "");
            if (loginUrl.isEmpty() || state.isEmpty()) {
                startError = "上游未返回授权链接";
                showFailed("上游未返回授权链接，请稍后重试。");
                return;
            }
            setLinkReady(true);
            startedAt = System.currentTimeMillis();
            statusView.setText("已生成授权链接，请在浏览器中完成 MiniMax 登录…");
            if (urlView != null) {
                urlView.setVisibility(View.VISIBLE);
                urlView.setText(loginUrl);
            }
            openBrowser();
            startPoll(new Runnable() {
                @Override
                public void run() {
                    pollMinimax();
                }
            });
        });
    }

    /**
     * pollMinimax 轮询 MiniMax 登录结果（GET /admin/login/minimax/poll?nonce=）。
     *
     * 服务端语义（见 minimax_login.go）：{done:false,message} 未完成；
     * {done:true,uid,nickname,agent_id} 成功并已落盘进池；404 nonce 过期；410 超 10 分钟。
     */
    private void pollMinimax() {
        Bg.run(this, "minimaxPoll", () -> api.minimaxLoginPoll(state), (d, err) -> {
            if (done) return;
            if (statusView == null) return;
            if (err != null) {
                GatewayApi.ApiException ae = err instanceof GatewayApi.ApiException
                    ? (GatewayApi.ApiException) err : null;
                if (ae != null && ae.code == 404) {
                    showFailed("该登录会话已过期，请点「换个平台」重新发起。");
                    return;
                }
                if (ae != null && ae.code == 410) {
                    showFailed("登录超时（超过 10 分钟未完成），请点「换个平台」重新发起。");
                    return;
                }
                statusView.setText("等待中…（" + com.wb2hub.app.ui.DashboardPage.messageOf(err) + "）");
                scheduleNext(this::pollMinimax);
                return;
            }
            if (Json.bool(d, "done", false)) {
                String nick = Json.str(d, "nickname", "");
                String uid = Json.str(d, "uid", "");
                statusView.setText("");
                showDone("已添加 MiniMax 账号"
                    + (nick.isEmpty() ? "" : "：" + com.wb2hub.app.ui.AccountsPage.maskAccount(nick))
                    + (uid.isEmpty() ? "" : "（" + uid + "）"));
                return;
            }
            String msg = Json.str(d, "message", "等待授权…");
            long sec = (System.currentTimeMillis() - startedAt) / 1000;
            statusView.setText("等待 MiniMax 授权… " + sec + "s\n" + msg
                + "\n\n浏览器里确认授权后本页会自动完成，无需手动返回。");
            scheduleNext(this::pollMinimax);
        });
    }

    // ── cn / global 设备授权流 ──────────────────────────────────────────────

    private void startDeviceFlow(final String realm) {
        statusView.setText("正在向 " + platformLabel() + " 申请登录链接…");
        Bg.run(this, "loginStart", () -> api.loginStart(realm), (d, err) -> {
            if (err != null) {
                startError = com.wb2hub.app.ui.DashboardPage.messageOf(err);
                showFailed("申请失败：" + startError);
                return;
            }
            loginUrl = Json.str(d, "login_url", "");
            state = Json.str(d, "state", "");
            if (loginUrl.isEmpty() || state.isEmpty()) {
                startError = "上游未返回登录链接";
                showFailed("上游未返回登录链接，请稍后重试。");
                return;
            }
            setLinkReady(true);
            startedAt = System.currentTimeMillis();
            statusView.setText("已生成登录链接，请在浏览器中完成授权…");
            if (urlView != null) {
                urlView.setVisibility(View.VISIBLE);
                urlView.setText(loginUrl);
            }
            openBrowser();
            startPoll(new Runnable() {
                @Override
                public void run() {
                    pollDevice();
                }
            });
        });
    }

    private void pollDevice() {
        Bg.run(this, "loginPoll", () -> api.loginPoll(state), (d, err) -> {
            if (done) return;
            // 用户可能在轮询间隙切到了 CodeArts 选择页 / AK 表单（那些页面上
            // statusView 已被置空）。此时本次回调已无展示目标，直接放弃 ——
            // 不加这一道的话，每次轮询回来都会 NPE。
            if (statusView == null) return;
            if (err != null) {
                GatewayApi.ApiException ae = err instanceof GatewayApi.ApiException
                    ? (GatewayApi.ApiException) err : null;
                if (ae != null && ae.code == 404) {
                    // state 过期（超过 30 分钟未完成）或已被消费。
                    showFailed("该登录会话已过期，请点「换个平台」重新发起。");
                    return;
                }
                statusView.setText("等待中…（" + com.wb2hub.app.ui.DashboardPage.messageOf(err) + "）");
                scheduleNext(this::pollDevice);
                return;
            }
            if (Json.bool(d, "done", false)) {
                String nick = Json.str(d, "nickname", "");
                String uid = Json.str(d, "uid", "");
                statusView.setText("");
                showDone("已添加 " + platformLabel() + " 账号"
                    + (nick.isEmpty() ? "" : "：" + com.wb2hub.app.ui.AccountsPage.maskAccount(nick))
                    + (uid.isEmpty() ? "" : "（" + uid + "）"));
                return;
            }
            String msg = Json.str(d, "message", "等待授权…");
            long sec = (System.currentTimeMillis() - startedAt) / 1000;
            statusView.setText("等待授权… " + sec + "s\n" + msg
                + "\n\n如果浏览器页面已完成授权但这里一直等待，"
                + "可能是上游仍在处理，请再稍等片刻。");
            scheduleNext(this::pollDevice);
        });
    }

// ── trae：本地回调 OAuth（与 codearts 同性质，无 AK/SK 分支）──────────

    /**
     * startTrae 启动 Trae 登录：POST /admin/login/trae/start → 拿 login_url → 唤起浏览器 → 轮询。
     *
     * ★ 与 cn/global 的关键差异（决定了面板要怎么写）：
     *
     * cn/global 的回调由**上游托管**，面板只轮询 /admin/login/poll。
     * Trae 是**本地回调**：网关自己起一个 127.0.0.1:18080 的 HTTP 服务器接收浏览器
     * 回调（回调里直接带凭证）。这与 codearts 同性质，因此流程也更像 codearts：
     * 拿到 URL 后唤起浏览器，同时轮询 /admin/login/trae/poll。
     *
     * ★ 端口独占（单飞）：18080 一次只能有一个登录流程。服务端在 start 时会先
     * stop 掉上一条，所以重复点"Trae"是安全的（不会"点了没反应"）。
     * 若 start 返回 409 callback_port_busy，说明**别的程序**占着 18080 ——
     * 必须把原因如实告诉用户，而不是笼统的"启动失败"。
     */
    private void startTrae() {
        statusView.setText("正在启动 Trae 授权流程…");
        Bg.run(this, "traeStart", () -> api.traeLoginStart(), (d, err) -> {
            if (err != null) {
                GatewayApi.ApiException ae = err instanceof GatewayApi.ApiException
                    ? (GatewayApi.ApiException) err : null;
                String msg = com.wb2hub.app.ui.DashboardPage.messageOf(err);
                // 409 是端口被占：这是**唯一**需要用户自己处理的可行动错误，
                // 提示里要直接给出端口号与动作，别让他去猜。
                if (ae != null && ae.code == 409) {
                    startError = "回调端口 18080 被占用";
                    showFailed("回调端口 18080 被占用，无法启动 Trae 登录。\n\n"
                        + "请关闭占用该端口的程序后重试（或换用其他登录方式）。\n\n" + msg);
                    return;
                }
                startError = msg;
                showFailed("启动失败：" + startError);
                return;
            }
            loginUrl = Json.str(d, "login_url", "");
            if (loginUrl.isEmpty()) {
                startError = "上游未返回授权链接";
                showFailed("上游未返回授权链接，请稍后重试。");
                return;
            }
            setLinkReady(true);
            startedAt = System.currentTimeMillis();
            statusView.setText("已启动本地回调服务（127.0.0.1:18080），"
                + "请在浏览器中完成 Trae 登录…");
            if (urlView != null) {
                urlView.setVisibility(View.VISIBLE);
                urlView.setText(loginUrl);
            }
            openBrowser();
            startPoll(new Runnable() {
                @Override
                public void run() {
                    pollTrae();
                }
            });
        });
    }

    /**
     * pollTrae 轮询 Trae 登录结果。
     *
     * 服务端 poll 的 state 语义（见 trae_login.go）：
     *
     *	none    尚未发起
     *	pending 进行中（浏览器还没回调）
     *	success 成功（附带 uid/nickname，且服务端已关掉回调服务器）
     *	failed  失败（附带 error）
     *	canceled 用户取消
     *
     * ★ 失败与取消都要**停下来**：Trae 的回调服务器在 success/failed 后都会被关掉，
     * 继续轮询只会一直拿到同一个终态。用 showFailed 收尾（它内部 stopPoll）。
     */
    private void pollTrae() {
        Bg.run(this, "traePoll", () -> api.traeLoginPoll(), (d, err) -> {
            if (done) return;
            // 同其他流程：切走后 statusView 为 null，本次回调放弃（防 NPE）。
            if (statusView == null) return;
            if (err != null) {
                statusView.setText("等待中…（" + com.wb2hub.app.ui.DashboardPage.messageOf(err) + "）");
                scheduleNext(this::pollTrae);
                return;
            }
            String st = Json.str(d, "state", "");
            switch (st) {
                case "success": {
                    String nick = Json.str(d, "nickname", "");
                    String uid = Json.str(d, "uid", "");
                    statusView.setText("");
                    showDone("已添加 Trae 账号"
                        + (nick.isEmpty() ? "" : "：" + com.wb2hub.app.ui.AccountsPage.maskAccount(nick))
                        + (uid.isEmpty() ? "" : "（" + uid + "）"));
                    return;
                }
                case "failed": {
                    String e = Json.str(d, "error", "");
                    showFailed("Trae 授权失败" + (e.isEmpty() ? "" : "：" + e)
                        + "\n\n可以点「换个平台」重新发起。");
                    return;
                }
                case "canceled": {
                    showFailed("Trae 登录已取消。点「换个平台」可重新发起。");
                    return;
                }
                case "none": {
                    // 服务端没有活着的流程（可能超时被清）。别让用户干等。
                    showFailed("未找到进行中的 Trae 登录流程（可能已超时）。"
                        + "\n\n点「换个平台」重新发起。");
                    return;
                }
            }
            // pending：继续等
            long sec = (System.currentTimeMillis() - startedAt) / 1000;
            statusView.setText("等待 Trae 授权… " + sec + "s\n"
                + "浏览器里完成登录后会自动回调到本机端口 18080。\n\n"
                + "如果浏览器页面已完成登录但这里一直等待，可能是回调未打回本机，"
                + "请确认没有其他程序占用 18080 端口。");
            scheduleNext(this::pollTrae);
        });
    }

    // ── qoder：设备码 PKCE 轮询（选区域 → start → poll）──────────────────

    /**
     * showQoderChoice 让用户在「国内版」与「国际版」之间选一个区域再发起授权。
     *
     * ★ 为什么恢复这个选择页（2.43）：早前一度改成直接走国内版，理由是"国际版
     * 没有每日签到活动"。该结论**已被推翻**——真机直打上游复核（直带 UMID 头）：
     * 国际版（qoder.sh）账号的 `campaigns` 里**确实有** `CLAIM_BENEFIT` 活动，
     * 且网关注入 UMID 风控头后能成功领取（实测某国际版号 100 → 200 Credits）。
     * 早前"签不到"的真因是**缺 UMID 头**，不是"国际版没这活动"。
     *
     * 因此国际版对用户是有价值的：账号属于哪个区域只有用户自己知道，
     * 猜错会得到"参数无效/授权失败"、且与"账号问题"难区分 —— 给一个明确的二选一，
     * 比让用户重试两次靠谱。两个区域的**上游地址、client 与签名域都不同**，
     * 由 `startQoder(realm)` 按 realm 分别处理。
     */
    private void showQoderChoice() {
        flowBox.removeAllViews();
        stopPoll();
        // 选择页上没有这些流程控件，置空以免别处误设（startQoder 会按需重建）。
        statusView = null;
        reopenBtn = null;
        copyBtn = null;

        LinearLayout card = Ui.card(this);
        card.addView(Ui.title(this, "选择 Qoder 区域"));
        TextView why = Ui.text(this,
            "Qoder 分国内版与国际版，两个区域是**各自独立的账号体系**。\n\n"
                + "· 国内版：qoder.com.cn（阿里国内站）\n"
                + "· 国际版：qoder.sh（海外站）\n\n"
                + "你注册/登录时用的是哪个，就用哪个。选错会提示「参数无效/授权失败」，"
                + "这和「账号本身有问题」看起来一样，容易白折腾——所以这里先分清。",
            Design.FS_SMALL, Design.TEXT_SECONDARY());
        why.setLineSpacing(Ui.dp(this, 4f), 1f);
        why.setPadding(0, Ui.dp(this, Design.GAP_SM), 0, 0);
        card.addView(why);

        LinearLayout rowA = Ui.row(this);
        rowA.setPadding(0, Ui.dp(this, Design.GAP), 0, 0);
        TextView cn = Ui.text(this, "国内版（qoder.com.cn）", Design.FS_MICRO, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(this, cn);
        cn.setOnClickListener(v -> startQoder("cn"));
        rowA.addView(cn);
        rowA.addView(Ui.spacer(this));
        TextView intl = Ui.text(this, "国际版（qoder.sh）", Design.FS_MICRO, Design.ACCENT());
        Ui.asGhostButton(this, intl);
        intl.setOnClickListener(v -> startQoder("intl"));
        rowA.addView(intl);
        card.addView(rowA);

        LinearLayout backRow = Ui.row(this);
        backRow.setPadding(0, Ui.dp(this, Design.GAP), 0, 0);
        TextView back = Ui.text(this, "‹ 换个平台", Design.FS_MICRO, Design.TEXT_SECONDARY());
        back.setOnClickListener(v -> resetFlow());
        backRow.addView(back);
        backRow.addView(Ui.spacer(this));
        card.addView(backRow);
        flowBox.addView(card);
    }

    /**
     * startQoder 发起 Qoder 设备码登录：POST /admin/login/qoder/start → 拿 login_url →
     * 唤起浏览器 → 轮询 /admin/login/qoder/poll（带 nonce）。
     *
     * ★ 与 trae/codearts 的关键差异：**没有本地回调端口**。
     * Qoder 是设备码授权（用户在某页面确认，我们轮询 deviceToken），
     * 所以不需要回调服务器、没有 18080 端口独占问题、也不需要 cancel。
     *
     * nonce 存在 state 字段里（复用已有的进度保存机制），onSaveInstanceState 会带上。
     */
    private void startQoder(final String realm) {
        if (statusView == null || reopenBtn == null) {
            // 从选择页过来时流程控件还没建，先搭起来（否则后续 setText 会 NPE）。
            showFlow();
        }
        statusView.setText("正在向 Qoder 申请授权链接…");
        Bg.run(this, "qoderStart", () -> api.qoderLoginStart(realm), (d, err) -> {
            if (err != null) {
                startError = com.wb2hub.app.ui.DashboardPage.messageOf(err);
                showFailed("申请失败：" + startError);
                return;
            }
            loginUrl = Json.str(d, "login_url", "");
            state = Json.str(d, "nonce", "");
            if (loginUrl.isEmpty() || state.isEmpty()) {
                startError = "上游未返回授权链接";
                showFailed("上游未返回授权链接，请稍后重试。");
                return;
            }
            setLinkReady(true);
            startedAt = System.currentTimeMillis();
            statusView.setText("已生成授权链接，请在浏览器中完成 Qoder 登录…");
            if (urlView != null) {
                urlView.setVisibility(View.VISIBLE);
                urlView.setText(loginUrl);
            }
            openBrowser();
            startPoll(new Runnable() {
                @Override
                public void run() {
                    pollQoder();
                }
            });
        });
    }

    /**
     * pollQoder 轮询 Qoder 登录结果（GET /admin/login/qoder/poll?nonce=）。
     *
     * 服务端语义（见 admin_qoder_login.go）：
     *   {done:false, message} 未完成（HTTP 202/404 表示"用户还没授权"，不是错误）
     *   {done:true, uid, nickname} 成功（已落盘进池）
     *   404 unknown_nonce    nonce 过期/不存在
     *   410 login_expired    超过 10 分钟
     *
     * ★ 与 trae 的差别：Qoder 用 done 布尔 + 404/410，没有 trae 那套
     * state=pending/success/failed 枚举。这里严格按服务端的**真实返回**判读。
     */
    private void pollQoder() {
        Bg.run(this, "qoderPoll", () -> api.qoderLoginPoll(state), (d, err) -> {
            if (done) return;
            if (statusView == null) return;
            if (err != null) {
                GatewayApi.ApiException ae = err instanceof GatewayApi.ApiException
                    ? (GatewayApi.ApiException) err : null;
                if (ae != null && ae.code == 404) {
                    showFailed("该登录会话已过期，请点「换个平台」重新发起。");
                    return;
                }
                if (ae != null && ae.code == 410) {
                    showFailed("登录超时（超过 10 分钟未完成），请点「换个平台」重新发起。");
                    return;
                }
                statusView.setText("等待中…（" + com.wb2hub.app.ui.DashboardPage.messageOf(err) + "）");
                scheduleNext(this::pollQoder);
                return;
            }
            if (Json.bool(d, "done", false)) {
                String nick = Json.str(d, "nickname", "");
                String uid = Json.str(d, "uid", "");
                statusView.setText("");
                showDone("已添加 Qoder 账号"
                    + (nick.isEmpty() ? "" : "：" + com.wb2hub.app.ui.AccountsPage.maskAccount(nick))
                    + (uid.isEmpty() ? "" : "（" + uid + "）"));
                return;
            }
            String msg = Json.str(d, "message", "等待授权…");
            long sec = (System.currentTimeMillis() - startedAt) / 1000;
            statusView.setText("等待 Qoder 授权… " + sec + "s\n" + msg
                + "\n\n浏览器里确认授权后本页会自动完成，无需手动返回。");
            scheduleNext(this::pollQoder);
        });
    }

    // ── codearts：两条路（AK/SK 直录 / 浏览器授权）────────────────────────

    /**
     * showCodeartsChoice 让用户先在「AK/SK 直录」与「浏览器授权」之间选一条。
     *
     * ★ 为什么必须给这个选择页，而不是直接开浏览器：
     *
     * CodeArts 的 OAuth 是**本地回调**设计 —— 华为云门户授权成功后重定向到
     * http://127.0.0.1:{port}/oauth/callback，由网关进程接住并换取凭据。
     * 这套流程是为桌面浏览器设计的。真机实测（用户录屏）：手机浏览器打开门户后
     * **永远停在"登录中…"**，前端根本不渲染，用户既授权不了也拿不到 code，
     * 而面板还在旁边count秒数 —— 整个过程用户能做的只有干等。
     *
     * 华为云控制台的「我的凭证 → 访问密钥」可以直接签发 AK/SK/SecurityToken，
     * 一次复制三个值贴进来就行，比 OAuth 更稳（长期凭据，不随会话失效）。
     * 因此把它作为**首选**呈现，浏览器授权保留为备选（桌面/平板或许可用）。
     */
    private void showCodeartsChoice() {
        flowBox.removeAllViews();
        stopPoll();
        // 选择页上没有这些控件，置空以免别处误用（startCodearts 会按需重建）。
        statusView = null;
        reopenBtn = null;
        copyBtn = null;
        LinearLayout card = Ui.card(this);
        card.addView(Ui.title(this, "华为 CodeArts 接入方式"));

        TextView why = Ui.text(this,
            "推荐用「AK/SK 直录」。\n\n"
                + "原因：浏览器授权依赖把授权结果回调到本机端口，这套流程是为电脑浏览器"
                + "设计的。在手机浏览器上，华为云门户页面往往一直停在「登录中…」转圈，"
                + "授权根本无法完成 —— 这不是网络问题，是页面本身在移动端浏览器里跑不起来。",
            Design.FS_SMALL, Design.TEXT_SECONDARY());
        why.setLineSpacing(Ui.dp(this, 4f), 1f);
        why.setPadding(0, Ui.dp(this, Design.GAP_SM), 0, 0);
        card.addView(why);

        LinearLayout rowA = Ui.row(this);
        rowA.setPadding(0, Ui.dp(this, Design.GAP), 0, 0);
        TextView ak = Ui.text(this, "AK/SK 直录（推荐）", Design.FS_MICRO, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(this, ak);
        ak.setOnClickListener(v -> showAkForm());
        rowA.addView(ak);
        rowA.addView(Ui.spacer(this));

        TextView via = Ui.text(this, "改用浏览器授权", Design.FS_MICRO, Design.ACCENT());
        Ui.asGhostButton(this, via);
        via.setOnClickListener(v -> {
            showFlow();
            startCodearts();
        });
        rowA.addView(via);
        card.addView(rowA);

        // 取 AK/SK 的路径要写死到"点哪几下"，否则用户会在控制台里迷路。
        LinearLayout help = Ui.card(this);
        help.addView(Ui.title(this, "AK/SK 从哪里拿"));
        TextView steps = Ui.text(this,
            "1. 手机或电脑浏览器打开 console.huaweicloud.com\n"
                + "2. 登录后右上角账号名 → 「我的凭证」\n"
                + "3. 左侧选「访问密钥」→ 「新增访问密钥」\n"
                + "4. 下载的 CSV 里有 Access Key Id / Secret Access Key\n\n"
                + "只需上面这两个值。Security Token 是「临时访问密钥」才有的字段，"
                + "用长期访问密钥时它为空即可 —— 留空是正确的，不影响使用。",
            Design.FS_SMALL, Design.TEXT_SECONDARY());
        steps.setLineSpacing(Ui.dp(this, 4f), 1f);
        steps.setPadding(0, Ui.dp(this, Design.GAP_SM), 0, 0);
        help.addView(steps);

        LinearLayout backRow = Ui.row(this);
        backRow.setPadding(0, Ui.dp(this, Design.GAP), 0, 0);
        TextView back = Ui.text(this, "‹ 换个平台", Design.FS_MICRO, Design.TEXT_SECONDARY());
        back.setOnClickListener(v -> resetFlow());
        backRow.addView(back);
        backRow.addView(Ui.spacer(this));
        help.addView(backRow);

        flowBox.addView(card);
        flowBox.addView(Ui.gap(this, Design.GAP));
        flowBox.addView(help);
    }

    /** showAkForm AK/SK 录入表单（AK/SK 必填，Security Token 可选）。 */
    private void showAkForm() {
        flowBox.removeAllViews();
        stopPoll();
        statusView = null;
        reopenBtn = null;
        copyBtn = null;

        LinearLayout card = Ui.card(this);
        card.addView(Ui.title(this, "粘贴 AK/SK"));

        akBox = akField(card, "Access Key Id", "例如 HPUAAxxxxxxxxxxxxxx");
        skBox = akField(card, "Secret Access Key", "CSV 里的 secret 列");
        // Security Token 明确标注可选：它是「临时访问密钥」才有的字段，
        // 长期访问密钥（控制台「我的凭证 → 访问密钥」签发）没有它，留空即可。
        // 旧版把它当必填，用户拿长期 AK/SK 时会卡在"还缺 Security Token"，
        // 而实际上他手上的凭据完全可用 —— 这是"账户还没好"的一个直接成因。
        stBox = akField(card, "Security Token（可选，长期密钥留空）",
            "只有「临时访问密钥」才需要填");
        nameBox = akField(card, "备注名（可选）", "留空则用 AK 末 8 位");

        akHint = Ui.micro(this, "");
        akHint.setPadding(0, Ui.dp(this, Design.GAP_SM), 0, 0);
        card.addView(akHint);

        LinearLayout row = Ui.row(this);
        row.setPadding(0, Ui.dp(this, Design.GAP), 0, 0);
        TextView save = Ui.text(this, "保存并进池", Design.FS_MICRO, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(this, save);
        save.setOnClickListener(v -> submitAk());
        row.addView(save);
        row.addView(Ui.gap(this, Design.GAP_SM));
        TextView cancel = Ui.text(this, "返回", Design.FS_MICRO, Design.TEXT_SECONDARY());
        Ui.asGhostButton(this, cancel);
        cancel.setOnClickListener(v -> showCodeartsChoice());
        row.addView(cancel);
        row.addView(Ui.spacer(this));
        card.addView(row);

        TextView tip = Ui.micro(this, "凭据只写到本机网关的 auths 目录（权限 0600），"
            + "不会上传到任何第三方服务。面板也不会回显你填的 Secret。");
        tip.setLineSpacing(Ui.dp(this, 3f), 1f);
        tip.setPadding(0, Ui.dp(this, Design.GAP), 0, 0);
        card.addView(tip);

        flowBox.addView(card);
    }

    /** akField 在卡里加一个带标签的输入框。 */
    private EditText akField(LinearLayout card, String label, String hint) {
        TextView l = Ui.micro(this, label);
        l.setPadding(0, Ui.dp(this, Design.GAP_SM), 0, Ui.dp(this, 4f));
        card.addView(l);
        EditText e = new EditText(this);
        e.setHint(hint);
        e.setSingleLine(true);
        e.setTextSize(Design.FS_SMALL);
        e.setTextColor(Design.TEXT_PRIMARY());
        e.setHintTextColor(Design.TEXT_TERTIARY());
        e.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_INPUT,
            Design.GLASS_STROKE(), Design.STROKE_HAIR, this));
        e.setPadding(Ui.dp(this, 12f), Ui.dp(this, 10f), Ui.dp(this, 12f), Ui.dp(this, 10f));
        card.addView(e);
        return e;
    }

    /**
     * submitAk 提交 AK/SK 到网关。
     *
     * 前置校验放在本地做一遍（与服务端同规则），省一次往返，也让错误提示更即时。
     * 服务端仍会再校验一次 —— 面板校验只是体验优化，不是安全边界。
     *
     * ★ 只校验 AK/SK 两项。Security Token **不是**必填：它是「临时访问密钥」
     * （IAM OAuth / STS 换取，24h 过期）才有的字段；控制台「我的凭证 → 访问密钥」
     * 签发的长期访问密钥没有它，而且签名时**不该带** x-security-token 头 ——
     * 带上会让服务端按临时凭证解析，回 401 APIG.0301 验签失败。
     * 旧版把 ST 当必填，等于把官方推荐（也是手机端唯一可行）的接入方式堵死。
     */
    private void submitAk() {
        final String ak = akBox.getText().toString().trim();
        final String sk = skBox.getText().toString().trim();
        final String st = stBox.getText().toString().trim();
        final String name = nameBox.getText().toString().trim();

        String missing = "";
        if (ak.isEmpty()) missing = "Access Key Id";
        else if (sk.isEmpty()) missing = "Secret Access Key";
        if (!missing.isEmpty()) {
            toast("还缺：" + missing);
            akHint.setTextColor(Design.DANGER());
            akHint.setText("「" + missing + "」不能为空。"
                + "Access Key Id 与 Secret Access Key 是签名的必要材料，两个都要填；"
                + "Security Token 只有临时密钥才需要，留空不影响。");
            return;
        }

        akHint.setTextColor(Design.TEXT_SECONDARY());
        akHint.setText("正在保存…");
        Bg.run(this, "caImport", () -> api.codeartsImport(ak, sk, st, name), (d, err) -> {
            if (err != null) {
                akHint.setTextColor(Design.DANGER());
                akHint.setText("保存失败：" + com.wb2hub.app.ui.DashboardPage.messageOf(err));
                return;
            }
            String uid = Json.str(d, "uid", "");
            String note = Json.str(d, "note", "");
            showDone("已导入 CodeArts 账号" + (uid.isEmpty() ? "" : "：" + uid));
            if (!note.isEmpty()) toast(note);
        });
    }

    // ── codearts 本地回调流 ────────────────────────────────────────────────

    private void startCodearts() {
        if (statusView == null || reopenBtn == null) {
            // 选择页/AK 表单上没有这些控件。用户从那里点「改用浏览器授权」时，
            // 需要先把流程界面搭起来，否则后面每处 statusView.setText 都会 NPE。
            showFlow();
        }
        statusView.setText("正在启动华为云授权流程…");
        Bg.run(this, "caStart", () -> api.codeartsLoginStart(), (d, err) -> {
            if (err != null) {
                startError = com.wb2hub.app.ui.DashboardPage.messageOf(err);
                showFailed("启动失败：" + startError);
                return;
            }
            loginUrl = Json.str(d, "login_url", "");
            if (loginUrl.isEmpty()) {
                startError = "上游未返回授权链接";
                showFailed("上游未返回授权链接，请稍后重试。");
                return;
            }
            setLinkReady(true);
            startedAt = System.currentTimeMillis();
            boolean pending = Json.bool(d, "pending", false);
            statusView.setText(pending
                ? "已有进行中的授权流程，继续复用。请在浏览器中完成授权…"
                : "已启动本地回调服务，请在浏览器中完成华为账号授权…");
            if (urlView != null) {
                urlView.setVisibility(View.VISIBLE);
                urlView.setText(loginUrl);
            }
            openBrowser();
            startPoll(new Runnable() {
                @Override
                public void run() {
                    pollCodearts();
                }
            });
        });
    }

    private void pollCodearts() {
        Bg.run(this, "caStatus", () -> api.codeartsLoginStatus(), (d, err) -> {
            if (done) return;
            // 同 pollDevice：切到选择页/AK 表单后 statusView 为 null，本次回调放弃。
            if (statusView == null) return;
            if (err != null) {
                statusView.setText("等待中…（" + com.wb2hub.app.ui.DashboardPage.messageOf(err) + "）");
                scheduleNext(this::pollCodearts);
                return;
            }
            String result = Json.str(d, "last_result", "");
            if (result.startsWith("ok:")) {
                statusView.setText("");
                showDone("已添加 CodeArts 账号");
                return;
            }
            if (result.startsWith("failed:") || result.startsWith("save failed:")) {
                // 失败要能重来：提示用户换平台重试，或检查本地端口占用。
                showFailed("授权失败：" + result
                    + "\n\n可以点「换个平台」重新发起，或检查本地回调端口是否被占用。");
                return;
            }

            // ★ pending=false 表示服务端**已没有活着的回调监听** —— 必须停下来告诉用户，
            // 不能继续傻等。
            //
            // 原来的代码根本不读 pending，只会把秒数一直加上去。真机视频里就是这样：
            // 用户在浏览器看到华为云"登录成功"，面板却显示"等待华为账号授权… 12s"一直涨，
            // 秒数涨到 10 分钟才由 scheduleNext 报一句"登录超时"。**最关键的那十几秒里
            // 界面是完全沉默的**，用户根本不知道回调已经打空了。
            if (!Json.bool(d, "pending", true)) {
                showFailed("授权流程已失效（本地回调端口已关闭）。\n\n"
                    + "你刚才在浏览器里可能已经看到「登录成功」，但回调打回来时本机已无人监听。\n"
                    + "点下方「换个平台」再点一次该平台即可重新建立回调端口。");
                return;
            }

            long sec = (System.currentTimeMillis() - startedAt) / 1000;
            statusView.setText("等待华为账号授权… " + sec + "s\n"
                + "浏览器里完成登录后会自动回调到本机端口。");
            scheduleNext(this::pollCodearts);
        });
    }

    // ── 轮询控制 ────────────────────────────────────────────────────────────

    private void startPoll(Runnable step) {
        stopPoll();
        startedAt = System.currentTimeMillis();
        pollLoop = step;
        handler.postDelayed(pollLoop, POLL_MS);
    }

    private void scheduleNext(Runnable step) {
        if (done) return;
        if (System.currentTimeMillis() - startedAt > TIMEOUT_MS) {
            showFailed("登录超时（超过 10 分钟）。请点「换个平台」重新发起。");
            return;
        }
        handler.postDelayed(step, POLL_MS);
    }

    /** setLinkReady 拿到/丢失登录链接时同步按钮可用态。 */
    private void setLinkReady(boolean ready) {
        if (reopenBtn != null) reopenBtn.setEnabled(ready);
        if (copyBtn != null) copyBtn.setEnabled(ready);
        if (reopenBtn != null) reopenBtn.setAlpha(ready ? 1f : 0.45f);
        if (copyBtn != null) copyBtn.setAlpha(ready ? 1f : 0.45f);
    }

    private void stopPoll() {
        if (pollLoop != null) {
            handler.removeCallbacks(pollLoop);
            // ★ 必须置 null，不能只 removeCallbacks。
            //
            // onResume() 里会无条件把 pollLoop 重新 post 回去（从浏览器切回时立刻补一次
            // 轮询）。若这里只解除调度而保留引用，换平台后再回到本页，onResume 会把
            // **上一个平台的** pollLoop 复活 —— 于是点 CodeBuddy 却在轮询 CodeArts 的
            // 状态接口，界面标题写「正在登录 CodeBuddy」、正文却显示「等待华为账号授权…」。
            // 表现就是"两个平台都登不了"，实际是流程串台。
            pollLoop = null;
        }
    }

    // ── 浏览器交互 ──────────────────────────────────────────────────────────

    private void openBrowser() {
        if (loginUrl == null || loginUrl.isEmpty()) {
            toast(startError.isEmpty()
                ? "登录链接还在申请中，请稍候；长时间无反应请点「换个平台」重来"
                : "登录链接不可用：" + startError);
            return;
        }
        // 交给 Browser 的"首次选择并记住"策略（openSmartAsync，2.47）：
        //   无偏好 → 后台枚举浏览器（O(n) IPC，不能在主线程）→ 回主线程弹"用哪个打开"，
        //            选定即落盘；之后所有登录都直接用该浏览器。
        //   有偏好 → 直接用它打开（不枚举、不弹窗）。
        // ★ 必须异步：候选枚举对每个已安装应用各查一次，主线程同步跑会卡/ANR
        //   （这正是上一版"选择浏览器卡住"的根因）。
        Browser.openSmartAsync(this, loginUrl, () -> Dialog.info(this, "无法打开浏览器",
            "系统里没有可用的浏览器（或指定的浏览器已不可用）。请点「复制链接」，"
                + "在电脑或其他设备的浏览器里打开完成授权：\n\n" + loginUrl));
    }

    private void copyUrl() {
        if (loginUrl == null || loginUrl.isEmpty()) {
            toast(startError.isEmpty()
                ? "登录链接还在申请中，请稍候；长时间无反应请点「换个平台」重来"
                : "登录链接不可用：" + startError);
            return;
        }
        ClipboardManager cm = (ClipboardManager) getSystemService(Context.CLIPBOARD_SERVICE);
        if (cm == null) return;
        cm.setPrimaryClip(ClipData.newPlainText("wb2hub-login", loginUrl));
        toast("链接已复制");
    }

    private void toast(String s) {
        android.widget.Toast.makeText(this, s, android.widget.Toast.LENGTH_SHORT).show();
    }

    // ── 生命周期 ────────────────────────────────────────────────────────────

    @Override
    protected void onSaveInstanceState(Bundle b) {
        super.onSaveInstanceState(b);
        b.putString("platform", platform);
        b.putString("state", state);
        b.putString("loginUrl", loginUrl);
        b.putLong("startedAt", startedAt);
        b.putBoolean("done", done);
    }

    @Override
    protected void onResume() {
        super.onResume();
        // 从浏览器切回来：立刻补一次 poll，不让用户干等一个轮询周期。
        // platform 非空才补 —— 平台未选时 pollLoop 应为 null（stopPoll 已置空），
        // 这里是双保险，避免任何残留引用被复活成上一次的流程。
        if (!done && pollLoop != null && !platform.isEmpty()) {
            handler.removeCallbacks(pollLoop);
            handler.postDelayed(pollLoop, 300);
        }
    }

    @Override
    protected void onPause() {
        super.onPause();
        // 切到浏览器时不停止轮询：授权可能很快完成，保持轮询能让回来时已就绪。
    }

    @Override
    protected void onDestroy() {
        stopPoll();
        super.onDestroy();
    }
}
