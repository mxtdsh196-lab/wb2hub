// DebugPage.java — 调试台（API 调用 + 实时日志 + 公网暴露说明）。
//
// 面板要回答的最后一类问题："它真的能当 API 用吗？" 因此这里提供一个最小但完整的
// 聊天调试器：选模型 → 输提示词 → 看响应（含 token 用量与耗时）。
// 用真实链路验证，而不是给个 curl 命令让用户自己试。
//
// 日志流是第二个诉求：/admin/logs 按 channel 分流（chat/task/sys），
// 面板用 since 游标增量拉取 —— 轮询只传回新行，移动网络下这是必须的优化
// （全量拉取在日志多时每 2 秒要传几十 KB）。
package com.wb2hub.app.ui;

import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.graphics.Typeface;
import android.os.Build;
import android.view.Gravity;
import android.view.MotionEvent;
import android.view.View;
import android.view.ViewGroup;
import android.view.ViewParent;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

import com.wb2hub.app.Bg;
import com.wb2hub.app.GatewayService;
import com.wb2hub.app.MainActivity;
import com.wb2hub.app.net.GatewayApi;
import com.wb2hub.app.net.Json;

import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;

public class DebugPage extends Page {

    private static final long LOG_POLL_MS = 2000;
    private static final int LOG_LIMIT = 120;
    /** 日志文本缓冲上限（字符）：环形裁剪，防止长时间运行 OOM。 */
    private static final int LOG_BUFFER_CAP = 40000;
    /**
     * EDGE_SLOP 嵌套滚动边缘判定的容差像素。
     *
     * 为什么不能零容差：滚动是逐像素的，手指还按着的时候 sy 往往差 1~2px 才刚好
     * 贴到 max，用 sy >= max 严格比较会一直判 false —— 于是"已到底"永不成立，
     * 手势永远交不还给父层，页面就翻不动（实测手感即"划一下弹回去"）。
     * 8px 小于一行的行高，不会把"还没滚到底"误判成"已到底"。
     */
    private static final int EDGE_SLOP = 8;

    private final GatewayApi api;
    private final MainActivity main;

    // 调试表单
    private EditText modelBox;
    private EditText promptBox;
    private EditText tempBox;
    /** 系统提示词（2.62 Playground 增强）：非空时作为 messages[0] 的 system 角色。 */
    private EditText sysBox;
    /** 最大输出 token（2.62）：>0 才下发 max_tokens，空/0 用服务端默认。 */
    private EditText maxTokBox;
    private TextView resultView;
    private LinearLayout modelChips;
    /** heartbeatBox 心跳条容器（showStats 时动态填充 HeartbeatView + 图例）。 */
    private LinearLayout heartbeatBox;

    // 日志流
    private TextView logView;
    private final StringBuilder logBuf = new StringBuilder();
    private int logCursor;
    /**
     * logGen 日志缓冲世代号：切频道时自增，用于作废在飞的旧频道请求。
     *
     * 为什么需要它：Bg.run 无法取消已发出的请求，切换频道后旧频道的响应回来
     * 会把内容写进新频道的缓冲区并覆盖游标，造成日志混杂/丢行。
     */
    private int logGen;
    private String logChannel = "all";
    private ScrollView logScroll;
    /**
     * outerScroll 本页最外层滚动容器（build() 里创建的那一层）。
     *
     * 日志区改成 wrap_content 后，滚动由外层负责：自动跟随底部要滚外层，
     * 判断"用户是否翻到了底部"也要看外层，所以必须持一份引用。
     * 它由 build() 在创建时赋值——build() 总在 onEnter 之前跑完。
     */
    private ScrollView outerScroll;
    /** 日志封顶高度到顶时用的"跳到底部"提示条（跟随暂停时可见）。 */
    private LinearLayout logFollowFoot;
    private TextView diagBody;
    /**
     * diagLastText 诊断卡上一次真正写入的文本，用于跳过无变化的 setText。
     *
     * 为什么必须去重：refreshDiag 每 2 秒跑一次，而 TextView.setText 即使内容
     * 完全相同也会 requestLayout，进而让 wrap_content 的 card / col 重新测量、
     * 外层 ScrollView 重新布局并钳位 scrollY —— 诊断卡里有 「xx 秒前」这种
     * 每秒都在变的字段，正常情况下每轮都会变，但当页面稳定（无日志、无状态
     * 变化）时它是**逐字节相同**的。此时跳过 setText 就能整轮不触发重布局，
     * 这是"回弹"最直接的止损点。
     *
     * 日志侧早已有同样的守卫（见 pullLogs 的 contentEquals 判断），
     * 诊断侧此前漏了。
     */
    private String diagLastText = "";
    /**
     * logAutoScroll 是否把追加的新日志自动滚到底（跟随尾部）。
     * 判定见日志卡的 follow 监听器：需内层日志框与外层页面**都**处于底部。
     */
    private boolean logAutoScroll = true;
    /**
     * innerAtBottom / outerAtBottom 两个滚动区各自的"是否已滚到底"。
     *
     * 分开记录是必须的：原先外层/内层的 scrollY 混在同一套坐标里比较，
     * 判定互相污染（详见 follow 监听器注释）。
     */
    private boolean innerAtBottom = true;
    private boolean outerAtBottom = true;
    /**
     * touchAnchorY 嵌套滚动触摸仲裁时用的一次 MOVE 基准纵坐标。
     *
     * ⚠️ 单位是**屏幕坐标**（getRawY），不是视图内坐标 —— 用视图内坐标的话，
     * 手指移动会让基准跟着视图一起漂移，算出来的 dy 恒为 0，仲裁永远不生效。
     */
    private float touchAnchorY = 0f;
    /**
     * logDragOwner 本次手势已判定归属谁滚：true = 内层日志框，false = 外层页面。
     *
     * 为什么必须「一次手势内锁定」：滚动方向在过程中会反复跨越边缘阈值
     * （内层滚到底 → 交父层 → 父层滚了一点 → 内层又不在底了 → 抢回来 …），
     * 每次 MOVE 重新判定就会在两个滚动区之间来回撕扯，手感和"回弹"一模一样。
     * 正确的做法是 DOWN 时按当时的边缘状态定一次归属，MOVE 过程中不再改变。
     */
    private boolean logDragOwner = true;
    /** logBarrierArmed 本次手势是否已对父层上过拦截闸（避免每帧重复请求）。 */
    private boolean logBarrierArmed = false;
    /**
     * logTouching 手指当前是否正按在日志区上（DOWN..UP 期间为 true）。
     *
     * ★ 这是"回弹"的**首要**成因，必须单独记一个状态。
     *
     * 日志每 2s 轮询一次，每次拉到新行都会调 logView.setText()，随后若
     * logAutoScroll 为真就 fullScroll(FOCUS_DOWN) 把视口钉到底部。问题在于
     * logAutoScroll 是**手势结束时**才被更新的：用户刚按下手指还没拖动时，
     * 它仍是上一轮的值（通常为 true）。于是手指按住的那一刻，轮询回来就把
     * 视口拽到底 —— 用户想往上翻，却被程序按回底部，手感就是"一碰就弹"。
     *
     * 正确做法：只要手指还在屏幕上，程序**绝不**动滚动位置。用户松手后
     * 由 follow 监听器按当时的实际位置决定是否恢复跟随。
     */
    private boolean logTouching = false;
    /**
     * suppressScrollEvents 程序自身滚动期间置真，用于屏蔽 onScrollChange 回调。
     *
     * 轮询跟随 / 「跳到最新」都会调 fullScroll(FOCUS_DOWN)，而 fullScroll 同样会
     * 触发 OnScrollChangeListener。若不屏蔽，程序滚动会被当成"用户滚到底"，
     * 把 logAutoScroll 重新置真 —— 用户明明已经往上翻看历史，却被程序悄悄
     * 改回"跟随中"，下一条新日志一到就把视口拽回底部。
     * 用 try/finally 保护：即便 fullScroll 抛异常也必须复位，否则跟随功能会
     * 永久失效（比出异常本身更难排查）。
     */
    private boolean suppressScrollEvents = false;
    private Runnable logLoop;
    /**
     * smokeResult 二进制「试运行」的结果文本。
     *
     * 为什么要有它：上一轮诊断卡显示「二进制 12036434 字节、可执行=true、重启次数 0」——
     * 三项都正常，却还是连不上。这说明光看属性不够，必须**真的跑一次**：
     * exec 被 SELinux 拦下、动态链接器缺失、config 里某个字段触发 Go 侧 fail-fast
     * 退出，这些都不会体现在 canExecute() 上，只会体现在「跑起来的输出」里。
     */
    private String smokeResult = "（未运行）";
    /** smokeRunning 防止连点导致多个试运行进程同时抢端口。 */
    private boolean smokeRunning = false;

    public DebugPage(MainActivity host, GatewayApi api) {
        super(host);
        this.main = host;
        this.api = api;
    }

    @Override
    public String title() { return "调试"; }

    @Override
    protected View build(Context c) {
        LinearLayout col = Ui.column(c);
        int p = Ui.dp(c, Design.PAD_PAGE);
        col.setPadding(p, p, p, Ui.dp(c, 24f));

        // 诊断卡放最上面：网关连不上时，这是唯一能一眼看出成因的地方。
        col.addView(Ui.section(c, "网关自诊断"));
        col.addView(buildDiagCard(c));
        col.addView(Ui.gap(c, Design.GAP));

        col.addView(Ui.section(c, "API 调试"));
        col.addView(apiCard(c));
        col.addView(Ui.gap(c, Design.GAP));

        col.addView(exposureCard(c));
        col.addView(Ui.gap(c, Design.GAP));

        col.addView(Ui.section(c, "实时日志"));
        col.addView(logCard(c));

        // ★ 外层必须是**定高滚动容器**，不能让内容变化把页面重新撑一遍。
        //
        // "滑到最底下会弹回最顶上"的根因在这里：
        // col 的子项里放了诊断卡（每 2s 刷新文本）和日志卡（每 2s 追加文本），
        // 两者都是 wrap_content。只要文本一变，col 就重新测量、高度变化，外层
        // ScrollView 随即重新布局；重新布局时它会把 scrollY 钳进新的
        // [0, maxScroll] 区间 —— 若日志环形裁剪（LOG_BUFFER_CAP）正好让内容缩短，
        // maxScroll 变小，原本的 scrollY（已在底部）就**超出上界被直接钳回顶部**。
        // 表现即"滑到最底下突然弹回最顶上"。
        //
        // 切后台再切回来之所以正常：那次切换只是重新可见，并没有触发内容变化
        // → 重新布局，scrollY 保持不变，所以看起来"好了"。
        //
        // 对策有两层，缺一不可：
        //   ① 下面给 sv 设 smoothScrollbar/fillViewport 并禁用过度滚动动画；
        //   ② 记录并**恢复** scrollY（见 installScrollAnchor），让布局钳位后
        //      还能回到用户原本的位置。
        ScrollView sv = new ScrollView(c);
        sv.setClipToPadding(false);
        // 关掉边缘的拉伸/发光反馈：它会把 scrollY 短暂拉出合法区间再弹回，
        // 在"底部"这个位置尤其明显 —— 正是用户说的"回弹"。
        // ★ 无条件设（2.43）：minSdk=28，全设备支持；原来的 "SDK_INT>=S" 判断让
        // Android 11/12 上这条失效，白白留着回弹（本机是 Android 15 才没暴露）。
        sv.setOverScrollMode(View.OVER_SCROLL_NEVER);
        sv.addView(col);
        outerScroll = sv;
        installScrollAnchor(sv);
        return sv;
    }

    /**
     * installScrollAnchor 让外层 ScrollView 在重新布局后**保持**用户的滚动位置。
     *
     * 为什么需要：Android 的 ScrollView 在 onLayout 里会把 scrollY 钳进
     * [0, maxScroll]。日志页的内容高度是**动态**的（每 2s 追加日志，环形裁剪时
     * 还会缩短），一旦内容缩短，处于底部的 scrollY 就超出新上界，被直接归位到
     * 顶部 —— 用户看到的就是"滑到最底下弹回最顶上"。
     *
     * 做法：布局变化后按记录的位置还原。用户本来就在底部时，还原到**新的**底部
     * （内容变高了应该跟到新底），而不是还原到旧的绝对像素 —— 否则内容增长后
     * 视口会停在半空。
     *
     * ★ 第二版修正（本轮）—— 原实现有三处会让"还原"失效的缺陷：
     *
     *   ① 还原动作依赖 `post()` 且被 `if (suppressScrollEvents) return` 守卫：
     *      post 出去的回调执行时机不确定，若期间任何一次 fullScroll 的
     *      suppress 标志还没复位（见 jump 按钮那处 try/finally 的时序缺陷），
     *      这次还原就被**整段跳过** —— 恰恰是最需要它的时候。现在还原不再看
     *      suppress 标志（它本就该执行，只是不该反过来污染"用户意图"位）。
     *
     *   ② 只看 `outerScrollAnchorY < 0` 就 return，但"首次布局"之后若用户从未
     *      滚动，锚点仍是 -1 → 内容一缩短就直接钳顶且无人还原。现在把 -1 当作
     *      "锚点未知"而非"不用管"。
     *
     *   ③ 钳位后 `scrollY != target` 却在 post 里才纠正，中间那一帧用户能看见
     *      跳闪。现在同时挂 onLayoutChange，在**布局回调内**立即纠正。
     */
    private void installScrollAnchor(final ScrollView sv) {
        sv.addOnLayoutChangeListener((v, l, t, r, b, ol, ot, orr, ob) -> {
            if (logTouching || outerTouching) return;   // 手势中，别和用户抢
            // 锚点未知（首次布局 / 用户从未滚动）：此时唯一"不该丢"的位置就是
            // 顶部，而钳位的结果恰好也是顶部，无需干预。
            if (outerScrollAnchorY < 0) return;
            applyScrollAnchor(sv);
        });
        // ★ 外层自己的触摸守卫（2.22）。
        //
        // 原先只有 logTouching（手指按在**内层日志框**上），外层页面拖动时它是 false。
        // 而诊断卡每 2 秒就可能重布局一次，此时程序会在用户拖动过程中抢改 scrollY ——
        // 手感就是"拖着拖着被弹回去"。这与内层那个守卫是同一类问题，只是漏了外层。
        sv.setOnTouchListener((v, event) -> {
            switch (event.getActionMasked()) {
                case MotionEvent.ACTION_DOWN:
                    outerTouching = true;
                    break;
                case MotionEvent.ACTION_UP:
                case MotionEvent.ACTION_CANCEL:
                    outerTouching = false;
                    break;
                default:
                    break;
            }
            return false;   // 不消费：滚动手感仍由 ScrollView 自己提供
        });
        sv.setOnScrollChangeListener((v, sx, sy, osx, osy) -> {
            // 实时记录锚点：每次滚动都把"当前在哪、是否贴底"存下来，
            // 供上面那次布局还原使用。
            //
            // ⚠️ 这里**不能**加 suppressScrollEvents 守卫：程序滚动（跟随/跳到底）
            // 同样要更新锚点，否则锚点会停留在程序滚动之前的位置，下一次布局
            // 还原时又把视口拉回去，等于白跟一次。
            outerScrollAnchorY = sy;
            int max = 0;
            View child = sv.getChildAt(0);
            if (child != null) max = Math.max(0, child.getHeight() - sv.getHeight());
            outerScrollAtBottom = max <= 0 || sy >= max - EDGE_SLOP;
            // ★ 顺带把"内容锚点"也记下来（2.22）：见 contentAnchorView / contentAnchorDx。
            //   仅在**用户滚动**时更新，程序滚动不更新 —— 程序滚动是"我就要停在底部"，
            //   那种情况由 outerScrollAtBottom 分支处理，不需要内容锚点。
            if (!suppressScrollEvents) {
                captureContentAnchor(sv, child);
                outerAtBottom = outerScrollAtBottom;
                syncFollowFoot();
            }
        });
    }

    /**
     * outerTouching 手指是否正按在**外层页面**上（与 logTouching 是两个独立区域）。
     *
     * 为什么必须分开：logTouching 只在按到内层日志框时为真。用户在外层页面
     * （诊断卡 / API 调试卡那一带）拖动时它一直是 false，于是 2 秒一次的重布局
     * 会在拖动过程中抢改 scrollY。两个区域各自守各自的，才没有空档。
     *
     * ⚠️ 与 logTouching 一样，必须在页面离开时强制复位（见 onLeave），
     * 否则一次被系统抢走的手势会让它永久停在 true，所有程序滚动失效。
     */
    private boolean outerTouching = false;

    // ── 内容锚点（2.22）────────────────────────────────────────────────────
    //
    // ★ 为什么光有绝对像素锚点不够（这是"又会回弹"的根因）：
    //
    // refreshDiag 每 2 秒跑一次，诊断卡文本里的 「⑩ 探针错误：…（发生在 N 秒前）」
    // 含 ago() 的**秒级**读数字段。只要网关有过一次错误（DNS/TLS 故障期间必然有），
    // diagLastText 的去重就**每轮都判定为"变了"** → setText → requestLayout。
    //
    // 而诊断卡在页面**最顶部**，它一变高，下面所有内容整体下移。此时：
    //   · 用户实际盯着的**内容**（比如 API 调试卡的结果区）已经往下走了 Δ 像素；
    //   · 旧实现按 outerScrollAnchorY 这个**绝对像素**还原 → 视口没跟着走
    //     → 用户眼前的内容被顶走，看起来就是"自己弹了一下"。
    //
    // 修法：额外记住"视口顶部压在哪一个子 View 上、偏移多少"，还原时
    // 用子 View 的**新**位置反推 scrollY。子 View 下移多少，scrollY 就补多少，
    // 用户盯的内容就钉在原地不动。

    /** contentAnchorView 滚动时视口顶部所压的子 View（col 的直接子项）。 */
    private View contentAnchorView;
    /** contentAnchorDx 视口顶部越过 contentAnchorView 顶边的像素数。 */
    private int contentAnchorDx;

    /**
     * captureContentAnchor 记录"视口顶部当前压在哪"，供内容高度变化后反推位置。
     *
     * 实现：在 col 的直接子项里找到**第一个底边越过视口顶部的**，它就是
     * 用户最先看到的那块内容。用它的 top 做基准最稳：诊断卡（第 0 项）变高时，
     * 下面各项的 top 会等量增大，反推出来的 scrollY 自然等量补偿。
     *
     * 找不到（视口在全部内容之下，正常不会发生）则清空锚点，退回旧的像素逻辑。
     */
    private void captureContentAnchor(ScrollView sv, View col) {
        if (!(col instanceof ViewGroup)) { contentAnchorView = null; return; }
        ViewGroup g = (ViewGroup) col;
        int svTop = sv.getScrollY();
        View best = null;
        for (int i = 0; i < g.getChildCount(); i++) {
            View ch = g.getChildAt(i);
            if (ch.getBottom() > svTop) { best = ch; break; }
        }
        contentAnchorView = best;
        contentAnchorDx = best == null ? 0 : svTop - best.getTop();
    }

    /**
     * contentAnchorTarget 按内容锚点算出"内容应该保持在原处"所需的 scrollY。
     *
     * @return 目标 scrollY；无锚点时返回 -1 表示"用不了，请走像素逻辑"。
     */
    private int contentAnchorTarget(ScrollView sv, int max) {
        if (contentAnchorView == null) return -1;
        // 锚点 View 必须仍是当前 col 的子项（页面重建/换频道时会换实例）。
        View parentV = (View) contentAnchorView.getParent();
        if (parentV != sv.getChildAt(0)) return -1;
        int want = contentAnchorView.getTop() + contentAnchorDx;
        if (want < 0) want = 0;
        if (want > max) want = max;
        return want;
    }

    /**
     * applyScrollAnchor 把外层滚动位置还原到锚点（贴底则跟到新底）。
     *
     * 全程不读写 suppressScrollEvents：
     *   · 不读 —— 本方法的存在意义就是在布局钳位后抢救位置，任何"条件跳过"
     *     都可能让抢救失效（见 installScrollAnchor 注释 ①）；
     *   · 不写 —— scrollTo 会回调 onScrollChange，而那里**刻意**不加 suppress
     *     守卫（程序滚动也要更新锚点，否则下次还原又拉回去）。若在这里置位反而
     *     会污染判断。
     */
    private void applyScrollAnchor(ScrollView sv) {
        int max = 0;
        View child = sv.getChildAt(0);
        if (child != null) max = Math.max(0, child.getHeight() - sv.getHeight());

        // ★ 贴底时永远跟到**新**底（内容变高就跟着往下走），
        //   这一支不查内容锚点 —— 语义是"我就是要待在底部"，与内容位置无关。
        if (outerScrollAtBottom) {
            if (sv.getScrollY() != max) sv.scrollTo(0, max);
            return;
        }

        // ★ 非贴底：优先用**内容锚点**（2.22）。
        //
        // 为什么必须优先它：绝对像素锚点假设"内容高度没变"，而诊断卡里的
        // 「N 秒前」字段让它在网关有错误时**每 2 秒就变一次**（见 captureContentAnchor
        // 的长注释）。诊断卡在页面顶部，它变高会把下面所有内容整体下移，
        // 按旧像素还原就等于"不补偿这个下移" → 用户盯的内容被顶走 = 回弹。
        // 内容锚点记住的是"视口压在哪一块内容上"，子 View 下移多少就补偿多少。
        int byContent = contentAnchorTarget(sv, max);
        int target = byContent >= 0
            ? byContent
            : Math.min(outerScrollAnchorY, max);   // 无锚点才退回像素逻辑

        if (sv.getScrollY() != target) {
            sv.scrollTo(0, target);
        }
    }

    /** outerScrollAnchorY 外层滚动的锚点位置；-1 表示尚未记录（首次布局前）。 */
    private int outerScrollAnchorY = -1;
    /** outerScrollAtBottom 记录锚点时是否贴着底部（用于内容变化后跟到新底）。 */
    private boolean outerScrollAtBottom = false;

    // ── API 调试卡 ──────────────────────────────────────────────────────────

    // ── 网关自诊断卡 ────────────────────────────────────────────────────────

    /**
     * buildDiagCard 网关自诊断卡。
     *
     * 存在理由：顶栏「网关未就绪」这个红点背后有**至少五种成因**，而它们在界面上
     * 长得一模一样 —— 用户只能看到"未就绪"三个字，无法自查，只能靠猜和反复试。
     * 之前的版本正因如此，我和用户来回三轮才定位到根因。
     *
     * 这张卡把所有可能的成因**一次性摊开**：
     *   1. Service 实例是否存在      —— 区分「服务没起」与「服务起了但探不到」
     *   2. healthy / servable / 账号数 —— 三态的实际取值
     *   3. 探针端口 vs 面板端口       —— 两者是两个独立真相来源，不一致就会永远红点
     *   4. 探针最后一次错误           —— 直接区分 NetworkOnMainThread / Connect / 超时
     *   5. /healthz 响应体原文         —— 服务端到底答了什么
     *   6. 二进制路径与可执行性        —— exec 是否被设备拦下
     *   7. 重启次数                   —— 反复重启说明启动即崩
     *
     * 有了这些，一张截图就能定性，不需要再猜。
     */
    private View buildDiagCard(Context c) {
        LinearLayout card = Ui.card(c);
        card.addView(Ui.heading(c, "连接诊断"));

        diagBody = Ui.text(c, "读取中…", Design.FS_MICRO, Design.TEXT_SECONDARY());
        diagBody.setTypeface(Typeface.MONOSPACE);
        diagBody.setSingleLine(false);
        diagBody.setTextIsSelectable(true);   // 允许用户长按复制整段发给开发者
        card.addView(diagBody);

        // 试运行按钮：属性全都正常却连不上时，这是唯一能给出「死因原文」的手段。
        TextView run = Ui.text(c, "▶ 逐落点试运行（约 6 秒）", Design.FS_MICRO, Design.ACCENT());
        Ui.asGhostButton(c, run);
        run.setOnClickListener(v -> runSmokeTest());
        Ui.margin(run, c, 0, 10, 0, 0);
        card.addView(run);

        TextView tip = Ui.text(c,
            "长按上方内容可复制。若顶栏显示「网关未就绪」，先点上面按钮再截图发来。",
            Design.FS_MICRO, Design.TEXT_TERTIARY());
        tip.setSingleLine(false);
        card.addView(tip);

        refreshDiag();
        return card;
    }

    /**
     * refreshDiag 汇总诊断信息。
     *
     * 注意：这里**不发起网络请求**，只汇总已有的本地状态 —— 诊断卡本身不该受
     * "连不上网关"影响，否则故障时它也会跟着查不出东西。
     */
    private void refreshDiag() {
        if (diagBody == null) return;
        StringBuilder b = new StringBuilder();

        GatewayService svc = GatewayService.getInstance();
        b.append("① 服务实例：").append(svc == null ? "❌ 不存在（Service 未启动）" : "✅ 存在").append('\n');

        if (svc == null) {
            b.append('\n').append("Service 未启动，因此探针从不执行。\n")
             .append("→ 请到「设置」页点「重启网关」，或彻底卸载重装。");
            setDiagText(b.toString(), Design.DANGER());
            return;
        }

        b.append("② 前台态：").append(svc.foregroundOk ? "正常" : "❌ 未进入（服务可能被较早回收）").append('\n');
        b.append("③ 进程活着(healthy)：").append(svc.gatewayHealthy ? "是" : "否").append('\n');
        b.append("④ 可服务(servable)：").append(svc.gatewayServable ? "是" : "否").append('\n');
        b.append("⑤ 账号数：").append(svc.gatewayAccounts).append('\n');
        b.append("⑥ 重启次数：").append(svc.restartCount)
         .append(svc.restartCount > 0 ? "（>0 说明网关启动后退出过）" : "").append('\n');

        // 端口：探针与面板是两个独立来源，不一致是「永远红点」的经典成因
        int panelPort = api.port();
        int probePort = panelPort;
        try {
            java.lang.reflect.Method m = svc.getClass().getDeclaredMethod("probePort");
            m.setAccessible(true);
            probePort = (Integer) m.invoke(svc);
        } catch (Exception ignored) {}
        b.append("⑧ 面板端口：").append(panelPort).append('\n');
        b.append("⑨ 探针端口：").append(probePort)
         .append(probePort != panelPort ? "  ⚠️ 与面板不一致！" : "（一致）").append('\n');

        // 探针最近的失败原因 —— 这是定性最关键的一项。
        //
        // ★ 必须**带上发生时刻**：以前只显示一条裸错误串，而成功路径不清它，
        // 于是"三秒前已恢复"的网关在诊断页上仍挂着一条历史 ConnectException，
        // 与下面「⑪ 响应体有内容」并排看就像系统自相矛盾。
        // 现在写明"多久以前"，一眼能分出"当前故障"和"陈年残留"。
        String err = svc.lastProbeError;
        if (err == null || err.isEmpty()) {
            b.append("⑩ 探针错误：无（最近一次未报错）").append('\n');
        } else {
            long at = svc.lastProbeErrorAt;
            String age = at > 0 ? ago(System.currentTimeMillis() - at) : "时间未知";
            boolean stale = at > 0 && (System.currentTimeMillis() - at) > 30000;
            b.append("⑩ 探针错误：").append(err)
             .append("（发生在 ").append(age).append(" 前")
             .append(stale ? "，已过期：探针此后成功过，当前不是这个故障" : "")
             .append("）").append('\n');
        }

        // /healthz 响应体原文
        String body = svc.lastHealthBody;
        b.append("⑪ /healthz 响应：")
         .append(body == null || body.isEmpty()
             ? "（空 —— 探针从未成功收到响应）"
             : (body.length() > 120 ? body.substring(0, 120) + "…" : body))
         .append('\n');
        if (svc.lastProbeOkAt > 0) {
            b.append("⑪b 最近一次探针成功：")
             .append(ago(System.currentTimeMillis() - svc.lastProbeOkAt)).append(" 前")
             .append('\n');
        }

        // 二进制落点：Android 10+ 只有 nativeLibraryDir 允许 exec，
        // files/bin 只是兜底件，两个都要看，才知道当前用的是哪个。
        try {
            java.io.File bin = new java.io.File(main.getFilesDir(), "bin/wb2hub");
            b.append("⑫ 兜底件 files/bin：").append(bin.exists()
                ? "存在 " + bin.length() + " 字节 可执行=" + bin.canExecute()
                : "不存在（未复制）");
        } catch (Exception e) {
            b.append("⑫ 兜底件：读取失败 ").append(e.getMessage());
        }
        b.append('\n');

        // config.json 的 listen 原文 —— 所有端口困惑的源头，直接摊开
        try {
            java.io.File cfg = new java.io.File(main.getFilesDir(), "config.json");
            if (!cfg.isFile()) {
                b.append("⑬ config.json：❌ 不存在");
            } else {
                String text = readSmall(cfg, 512);
                int i = text.indexOf("\"listen\"");
                String listen = "未找到 listen 字段";
                if (i >= 0) {
                    int q1 = text.indexOf('"', i + 8);
                    int q2 = q1 >= 0 ? text.indexOf('"', q1 + 1) : -1;
                    if (q1 >= 0 && q2 > q1) listen = text.substring(q1 + 1, q2);
                }
                b.append("⑬ config.json 的 listen：").append(listen);
                if (!("127.0.0.1:" + panelPort).equals(listen)
                    && !("0.0.0.0:" + panelPort).equals(listen)) {
                    b.append("\n    ⚠️ 与面板端口 ").append(panelPort)
                     .append(" 不一致 —— 面板会连不上");
                }
            }
        } catch (Exception e) {
            b.append("⑬ config.json：读取失败 ").append(e.getMessage());
        }
        b.append('\n');

        // 源二进制是否存在（nativeLibraryDir）+ **实际权限位**
        //
        // 为什么必须看权限位而不是 canExecute()：/data/app 下的 .so 由系统安装时
        // 解压，属 system 所有，app 无权 chmod。若解压出来不是 0755，两个落点全废，
        // 而 canExecute() 在这种情形下仍可能返回 true（它读的是别的语义）。
        try {
            java.io.File src = new java.io.File(
                main.getApplicationInfo().nativeLibraryDir, "libwb2hub.so");
            b.append("⑭ 源 .so：").append(src.exists()
                ? "存在 " + src.length() + " 字节 权限=" + posixMode(src)
                : "❌ 不存在（APK 未正确打包 native lib）");
            b.append("\n    nativeLibraryDir：")
             .append(main.getApplicationInfo().nativeLibraryDir);
            b.append("\n    设备 ABI：").append(
                android.text.TextUtils.join(",", Build.SUPPORTED_ABIS));
        } catch (Exception e) {
            b.append("⑭ 源 .so：读取失败 ").append(e.getMessage());
        }
        b.append('\n');

        // ⑮⑯⑰⑱ 启动埋点 —— 上一轮「重启次数 0 + 二进制可执行」这个组合无法定性，
        // 必须知道 startGateway 到底有没有被调用、走到哪一步、子进程吐了什么。
        b.append("⑮ 启动尝试次数：").append(svc.startAttempts)
         .append(svc.startAttempts == 0 ? "  ❌ 从未被调用（Service 未 onCreate？）" : "")
         .append('\n');
        b.append("⑯ 最后启动阶段：").append(svc.lastStartStage).append('\n');
        String se = svc.lastStartError;
        if (se != null && !se.isEmpty()) {
            b.append("    启动异常：").append(se).append('\n');
        }
        int ec = svc.lastExitCode;
        b.append("⑰ 进程退出码：").append(ec).append('（')
         .append(ec == -999 ? "尚无进程退出过" :
                 ec == 0 ? "正常退出" :
                 ec == 1 ? "启动期错误/config 校验失败" :
                 ec < 0 ? "被信号杀死" : "非零退出")
         .append("）\n");
        String tail = svc.lastExitTail;
        if (tail != null && !tail.isEmpty()) {
            b.append("⑱ 进程最后输出：\n").append(clip(tail, 600)).append('\n');
        }

        // ⑲⑳ 当前落点 + exec 被拒原文 —— Android 10+ 私有目录禁 exec 是本次根因，
        // 这两个读数能直接证明"用的是哪个文件、被拒时系统说了什么"。
        b.append("⑲ 当前落点：").append(
            svc.binaryPath == null || svc.binaryPath.isEmpty() ? "（尚未确定）" : svc.binaryPath)
         .append('\n');
        if (svc.binaryPath != null && !svc.binaryPath.isEmpty()) {
            b.append("    权限=").append(posixMode(new java.io.File(svc.binaryPath))).append('\n');
        }
        String av = svc.lastExecArgv;
        if (av != null && !av.isEmpty()) {
            b.append("    命令行：").append(clip(av, 200)).append('\n');
        }
        String ee = svc.lastExecError;
        if (ee != null && !ee.isEmpty()) {
            b.append("⑳ exec 被拒原文：").append(clip(ee, 300)).append('\n');
        }

        // ㉑ 试运行结果 —— 真的 exec 一次，抓输出原文
        b.append("㉑ 试运行：").append(smokeRunning ? "运行中…" : smokeResult);

        setDiagText(b.toString(), svc.gatewayHealthy ? Design.TEXT_SECONDARY() : Design.WARN());
    }

    /**
     * setDiagText 写入诊断文本，内容未变则**完全不动** TextView。
     *
     * 仅在文本真的变化时才 setText/setTextColor：一次 setText 就会 requestLayout，
     * 进而引发外层 ScrollView 重新布局与 scrollY 钳位 —— 那正是"滑到底弹回顶部"
     * 的成因。颜色同理，单独的 setTextColor 也会 invalidate。
     */
    private void setDiagText(String text, int color) {
        if (diagBody == null) return;
        if (!text.contentEquals(diagLastText)) {
            diagBody.setText(text);
            diagLastText = text;
        }
        if (diagBody.getCurrentTextColor() != color) {
            diagBody.setTextColor(color);
        }
    }

    /**
     * posixMode 取文件实际权限位（rwxr-xr-x 形态）。
     *
     * Android 的 /data/app 与 /data/data 都支持 POSIX 属性查询；失败时回落
     * canExecute() 的三态描述 —— 但要看清：canExecute() 只反映"能不能"，
     * 而排查 exec 失败时我们需要的是"位到底设成什么样"。
     */
    private static String posixMode(java.io.File f) {
        try {
            java.util.Set<java.nio.file.attribute.PosixFilePermission> ps =
                java.nio.file.Files.getPosixFilePermissions(f.toPath());
            StringBuilder s = new StringBuilder();
            s.append(ps.contains(java.nio.file.attribute.PosixFilePermission.OWNER_READ) ? 'r' : '-');
            s.append(ps.contains(java.nio.file.attribute.PosixFilePermission.OWNER_WRITE) ? 'w' : '-');
            s.append(ps.contains(java.nio.file.attribute.PosixFilePermission.OWNER_EXECUTE) ? 'x' : '-');
            s.append(ps.contains(java.nio.file.attribute.PosixFilePermission.GROUP_READ) ? 'r' : '-');
            s.append(ps.contains(java.nio.file.attribute.PosixFilePermission.GROUP_WRITE) ? 'w' : '-');
            s.append(ps.contains(java.nio.file.attribute.PosixFilePermission.GROUP_EXECUTE) ? 'x' : '-');
            s.append(ps.contains(java.nio.file.attribute.PosixFilePermission.OTHERS_READ) ? 'r' : '-');
            s.append(ps.contains(java.nio.file.attribute.PosixFilePermission.OTHERS_WRITE) ? 'w' : '-');
            s.append(ps.contains(java.nio.file.attribute.PosixFilePermission.OTHERS_EXECUTE) ? 'x' : '-');
            return s.toString();
        } catch (Exception e) {
            return "未知(" + (f.canExecute() ? "可执行" : "不可执行") + ")";
        }
    }

    /** clip 截断长文本，避免日志把整张卡撑爆。 */
    private static String clip(String s, int n) {
        if (s == null) return "";
        return s.length() <= n ? s : s.substring(0, n) + "…（已截断）";
    }

    /**
     * ago 把毫秒差渲染成"多久以前"。
     *
     * 诊断页要区分"当前故障"和"陈年残留"——裸时间戳（2026-09-20 14:26:01）
     * 对不上手机当前时间，用户还得自己减；"3 秒前 / 12 分钟前"一眼就懂。
     */
    private static String ago(long ms) {
        if (ms < 0) ms = 0;
        long s = ms / 1000;
        if (s < 60) return s + " 秒";
        long m = s / 60;
        if (m < 60) return m + " 分钟";
        long h = m / 60;
        if (h < 24) return h + " 小时";
        return (h / 24) + " 天";
    }

    /**
     * runSmokeTest 现场 exec 一次网关二进制，抓它的输出原文。
     *
     * 这一步是必需的，不是锦上添花：诊断卡已经证明「二进制存在、1200 万字节、可执行位为
     * true、重启次数 0」，四个指标全绿却依然连不上。能同时解释这四件事的只剩一种情况 ——
     * **exec 本身失败了，或者进程起来后立刻退出，而输出被吞掉了**。属性读不出来，只有真跑
     * 一次才能看到 stderr 上写了什么（Go 侧 config 校验失败会打印原因再 exit 1）。
     *
     * 两个关键设计：
     *  1. 用**备用端口**起，避免和真正的网关抢 7863 —— 试运行不该把线上实例顶掉；
     *  2. 3 秒后 destroy()，试运行是采样，不是接管。
     */
    private void runSmokeTest() {
        if (smokeRunning) return;
        smokeRunning = true;
        smokeResult = "运行中…（约 3 秒）";
        refreshDiag();

        final Context ctx = main.getApplicationContext();
        // 直接用裸线程：Bg.run 走的是"按 key 去重 + 带 loading 态"的任务模型，
        // 而试运行是一次性采样，且必须在后台线程做 3 秒阻塞等待。
        Thread t = new Thread(() -> {
            String out;
            try {
                out = execSmoke(ctx);
            } catch (Throwable e) {
                out = "试运行本身异常：" + e.getClass().getSimpleName() + ": " + e.getMessage();
            }
            final String text = out;
            main.runOnUiThread(() -> {
                smokeRunning = false;
                smokeResult = text;
                refreshDiag();
            });
        });
        t.setDaemon(true);
        t.start();
    }

    /**
     * execSmoke 后台线程里**逐个落点**真跑一次。
     *
     * 两个落点都要试，不能只试一个：Android 10+ 规定私有目录禁 exec、nativeLibraryDir
     * 可执行，但个别 ROM 又反过来。只测一个就又会得出"我推断的那个对"的结论，而这次
     * 故障的教训正是**别用推断代替实测**。
     */
    private static String execSmoke(Context ctx) throws Exception {
        String libDir = ctx.getApplicationInfo().nativeLibraryDir;
        java.io.File c0 = new java.io.File(libDir, "libwb2hub.so");
        java.io.File c1 = new java.io.File(ctx.getFilesDir(), "bin/wb2hub");

        StringBuilder s = new StringBuilder();
        if (!c0.exists() && !c1.exists()) {
            return "❌ 两个落点都没有二进制：\n  " + c0.getAbsolutePath()
                 + "\n  " + c1.getAbsolutePath();
        }
        s.append(tryExec(ctx, c0, "① nativeLibraryDir（Android 10+ 官方唯一可行落点）", 18763));
        s.append('\n');
        if (c1.exists()) {
            s.append(tryExec(ctx, c1, "② files/bin（兜底件，Android 10+ 通常被 SELinux 拒）", 18764));
        } else {
            s.append("② files/bin：不存在（尚未复制）");
        }
        return s.toString();
    }

    /** tryExec 在指定落点上跑一次，返回人可读的结论。 */
    private static String tryExec(Context ctx, java.io.File bin, String label, int port) {
        StringBuilder s = new StringBuilder();
        s.append(label).append('\n');
        s.append("    路径：").append(bin.getAbsolutePath()).append('\n');
        if (!bin.exists()) { s.append("    ❌ 文件不存在"); return s.toString(); }
        s.append("    大小=").append(bin.length())
         .append("  canExecute=").append(bin.canExecute()).append('\n');

        // 复制 config 并换成备用端口：试运行不能把真网关顶掉
        java.io.File cfg = new java.io.File(ctx.getFilesDir(), "config.json");
        java.io.File alt = new java.io.File(ctx.getFilesDir(), "config.smoke" + port + ".json");
        String listenShown = "?";
        try {
            String text = cfg.isFile() ? readAll(cfg) : "{}";
            java.util.regex.Matcher m = java.util.regex.Pattern
                .compile("\"listen\"\\s*:\\s*\"([^\"]*)\"").matcher(text);
            StringBuffer sb = new StringBuffer();
            while (m.find()) {
                listenShown = m.group(1);
                m.appendReplacement(sb, "\"listen\": \"127.0.0.1:" + port + "\"");
            }
            m.appendTail(sb);
            java.io.FileOutputStream o = new java.io.FileOutputStream(alt);
            try { o.write(sb.toString().getBytes("UTF-8")); } finally { o.close(); }
        } catch (Exception e) {
            s.append("    ❌ 准备 config 失败：").append(e);
            return s.toString();
        }

        ProcessBuilder pb = new ProcessBuilder(
            bin.getAbsolutePath(), "-config", alt.getAbsolutePath());
        pb.directory(ctx.getFilesDir());
        pb.redirectErrorStream(true);   // stderr 才是死因所在，必须合并
        final Process proc;
        try {
            proc = pb.start();
        } catch (Throwable t) {
            // exec 被拦（SELinux / noexec / 缺 linker）就落在这一行 —— 最想要的证据
            s.append("    ❌ exec 被拒：").append(t.getClass().getName())
             .append(": ").append(t.getMessage());
            alt.delete();
            return s.toString();
        }

        final StringBuilder cap = new StringBuilder();
        Thread reader = new Thread(() -> {
            try {
                java.io.BufferedReader r = new java.io.BufferedReader(
                    new java.io.InputStreamReader(proc.getInputStream(), "UTF-8"));
                String line;
                while ((line = r.readLine()) != null && cap.length() < 4000) {
                    cap.append(line).append('\n');
                }
            } catch (Exception ignored) {}
        });
        reader.setDaemon(true);
        reader.start();

        try { Thread.sleep(3000); } catch (InterruptedException ignored) {}
        boolean alive;
        try { alive = proc.isAlive(); } catch (Throwable t) { alive = false; }
        int code = -1;
        if (!alive) { try { code = proc.waitFor(); } catch (Exception ignored) {} }
        proc.destroy();
        try { reader.join(500); } catch (Exception ignored) {}
        alt.delete();

        if (alive) {
            s.append("    ✅ exec 成功且 3 秒后仍存活（改用端口 ").append(port).append("）\n")
             .append("       → 这个落点可用，config 也合法。");
        } else {
            s.append("    ❌ 进程已退出，退出码=").append(code)
             .append(code == 1 ? "（Go 启动期错误：config 校验/端口占用）" :
                     code == 126 || code == 127 ? "（exec 被拒：权限或解释器）" :
                     code == 2 ? "（命令行参数问题）" :
                     code < 0 ? "（被信号杀死）" : "")
             .append('\n');
        }
        s.append("\n    原 listen=").append(listenShown).append(" → 试运行用 ").append(port);
        s.append("\n    输出原文：\n").append(cap.length() == 0 ? "（无任何输出）" : clip(cap.toString(), 1000));
        return s.toString();
    }

    /** readAll 读整个小文件（config.json 只有几 KB，全读没问题）。 */
    private static String readAll(java.io.File f) throws Exception {
        byte[] buf = new byte[(int) f.length()];
        java.io.FileInputStream in = new java.io.FileInputStream(f);
        try {
            int off = 0, r;
            while (off < buf.length && (r = in.read(buf, off, buf.length - off)) > 0) off += r;
            return new String(buf, 0, off, "UTF-8");
        } finally { in.close(); }
    }

    /** readSmall 读文件前 n 字节（诊断用，不关心完整内容）。 */
    private static String readSmall(java.io.File f, int n) throws Exception {
        byte[] buf = new byte[(int) Math.min(f.length(), n)];
        java.io.FileInputStream in = new java.io.FileInputStream(f);
        try {
            int off = 0, r;
            while (off < buf.length && (r = in.read(buf, off, buf.length - off)) > 0) off += r;
            return new String(buf, 0, off, "UTF-8");
        } finally {
            in.close();
        }
    }

    // ── API 调试卡 ──────────────────────────────────────────────────────────

    private View apiCard(Context c) {
        LinearLayout card = Ui.card(c);
        card.addView(Ui.heading(c, "对话接口自测"));

        TextView hint = Ui.micro(c, "直接调用本机 /v1/chat/completions，验证网关链路是否可用。");
        hint.setPadding(0, Ui.dp(c, 4f), 0, Ui.dp(c, Design.GAP));
        card.addView(hint);

        card.addView(Ui.micro(c, "模型（点选或手输，前缀决定上游）"));
        modelChips = Ui.column(c);
        modelChips.setPadding(0, Ui.dp(c, 6f), 0, Ui.dp(c, Design.GAP_SM));
        card.addView(modelChips);

        modelBox = input(c, "cn:deepseek-v3", false);
        card.addView(modelBox, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(c, 44f)));
        card.addView(Ui.gap(c, Design.GAP_SM));

        card.addView(Ui.micro(c, "提示词"));
        promptBox = input(c, "用一句话介绍你自己", true);
        promptBox.setSingleLine(false);
        promptBox.setMinLines(3);
        card.addView(promptBox, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(c, 84f)));
        card.addView(Ui.gap(c, Design.GAP_SM));

        // 系统提示词（2.62 Playground 增强）：可空；非空时作为 system 角色前置。
        card.addView(Ui.micro(c, "系统提示词（可空）"));
        sysBox = input(c, "你是一个简洁的中文助手", true);
        sysBox.setSingleLine(false);
        sysBox.setMinLines(2);
        card.addView(sysBox, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(c, 56f)));
        card.addView(Ui.gap(c, Design.GAP_SM));

        LinearLayout row = Ui.row(c);
        row.addView(Ui.micro(c, "温度"));
        row.addView(Ui.gap(c, Design.GAP_SM));
        tempBox = input(c, "0.7", false);
        tempBox.setInputType(android.text.InputType.TYPE_CLASS_NUMBER
            | android.text.InputType.TYPE_NUMBER_FLAG_DECIMAL);
        row.addView(tempBox, Ui.lp(Ui.dp(c, 64f), Ui.dp(c, 40f)));
        row.addView(Ui.gap(c, Design.GAP));
        row.addView(Ui.micro(c, "最大输出"));
        row.addView(Ui.gap(c, Design.GAP_SM));
        maxTokBox = input(c, "0", false);
        maxTokBox.setInputType(android.text.InputType.TYPE_CLASS_NUMBER);
        row.addView(maxTokBox, Ui.lp(Ui.dp(c, 72f), Ui.dp(c, 40f)));
        row.addView(Ui.spacer(c));

        TextView send = Ui.text(c, "发送请求", Design.FS_SMALL, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(c, send);
        send.setOnClickListener(v -> sendChat());
        row.addView(send);
        card.addView(row);

        TextView models = Ui.text(c, "列出可用模型", Design.FS_MICRO, Design.ACCENT());
        Ui.asGhostButton(c, models);
        models.setOnClickListener(v -> listModels());
        LinearLayout mrow = Ui.row(c);
        mrow.addView(models);
        mrow.addView(Ui.gap(c, Design.GAP_SM));
        // 「复制模型列表」（2.50）：把模型广场整份文本复制走，便于选型/分享。
        TextView copy = Ui.text(c, "复制列表", Design.FS_MICRO, Design.ACCENT());
        Ui.asGhostButton(c, copy);
        copy.setOnClickListener(v -> {
            String txt = resultView.getText().toString();
            if (txt == null || txt.isEmpty() || txt.startsWith("尚未")) {
                toast("先点「列出可用模型」拿到列表");
                return;
            }
            ClipboardManager cm = (ClipboardManager) ctx.getSystemService(Context.CLIPBOARD_SERVICE);
            if (cm != null) {
                cm.setPrimaryClip(ClipData.newPlainText("wb2hub-models", txt));
                toast("模型列表已复制（" + txt.length() + " 字）");
            }
        });
        mrow.addView(copy);
        mrow.addView(Ui.gap(c, Design.GAP_SM));
        TextView stats = Ui.text(c, "查看统计", Design.FS_MICRO, Design.ACCENT());
        Ui.asGhostButton(c, stats);
        stats.setOnClickListener(v -> showStats());
        mrow.addView(stats);
        mrow.setPadding(0, Ui.dp(c, Design.GAP_SM), 0, 0);
        card.addView(mrow);

        // ── 请求心跳条容器（2.54）：点「查看统计」后在这里画 "|||||" ──────────
        heartbeatBox = Ui.column(c);
        LinearLayout.LayoutParams hlp = Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT,
            ViewGroup.LayoutParams.WRAP_CONTENT);
        hlp.topMargin = Ui.dp(c, Design.GAP);
        heartbeatBox.setLayoutParams(hlp);
        heartbeatBox.setVisibility(View.GONE);
        card.addView(heartbeatBox);

        resultView = Ui.text(c, "尚未发起请求。", Design.FS_SMALL, Design.TEXT_SECONDARY());
        resultView.setTypeface(Typeface.MONOSPACE);
        resultView.setTextIsSelectable(true);
        resultView.setPadding(Ui.dp(c, 12f), Ui.dp(c, 12f), Ui.dp(c, 12f), Ui.dp(c, 12f));
        resultView.setBackground(Ui.solid(Design.FIELD_BG(), 12f, c));
        LinearLayout.LayoutParams rlp = Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT,
            ViewGroup.LayoutParams.WRAP_CONTENT);
        rlp.topMargin = Ui.dp(c, Design.GAP);
        resultView.setLayoutParams(rlp);
        card.addView(resultView);

        return card;
    }

    private EditText input(Context c, String hint, boolean multiline) {
        EditText e = new EditText(c);
        e.setHint(hint);
        e.setTextSize(Design.FS_SMALL);
        e.setTextColor(Design.TEXT_PRIMARY());
        e.setHintTextColor(Design.TEXT_TERTIARY());
        e.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_INPUT,
            Design.GLASS_STROKE(), Design.STROKE_HAIR, c));
        e.setPadding(Ui.dp(c, 13f), Ui.dp(c, 10f), Ui.dp(c, 13f), Ui.dp(c, 10f));
        if (multiline) {
            e.setGravity(Gravity.TOP | Gravity.START);
        } else {
            e.setSingleLine(true);
        }
        return e;
    }

    private void sendChat() {
        final String model = modelBox.getText().toString().trim();
        final String prompt = promptBox.getText().toString().trim();
        if (model.isEmpty() || prompt.isEmpty()) {
            toast("模型与提示词都不能为空");
            return;
        }
        double temp = 0.7;
        try {
            temp = Double.parseDouble(tempBox.getText().toString().trim());
        } catch (Exception ignored) {}
        final double t = temp;

        int maxTok = 0;
        try {
            maxTok = Integer.parseInt(maxTokBox.getText().toString().trim());
        } catch (Exception ignored) {}
        final int mt = maxTok;
        final String sys = sysBox.getText().toString().trim();

        resultView.setTextColor(Design.TEXT_SECONDARY());
        resultView.setText("请求中…（首次调用可能较慢，需要选号并连接上游）");
        final long t0 = System.currentTimeMillis();

        Bg.run(host, "chat", () -> api.chatEx(model, sys, prompt, t, mt), (d, err) -> {
            long cost = System.currentTimeMillis() - t0;
            if (err != null) {
                resultView.setTextColor(Design.DANGER());
                resultView.setText("请求失败（" + cost + "ms）\n\n"
                    + DashboardPage.messageOf(err));
                return;
            }
            resultView.setTextColor(Design.TEXT_PRIMARY());
            resultView.setText(formatChat(d, cost));
        });
    }

    /** formatChat 把 OpenAI 响应压成可读摘要（正文 + 用量 + 耗时 + 实际模型）。 */
    private String formatChat(Map<String, Object> d, long cost) {
        StringBuilder b = new StringBuilder();
        List<Map<String, Object>> choices = Json.arrOfMaps(d, "choices");
        if (!choices.isEmpty()) {
            Map<String, Object> msg = Json.map(choices.get(0), "message");
            String content = Json.str(msg, "content", "");
            if (content.isEmpty()) content = Json.str(choices.get(0), "text", "");
            b.append(content.isEmpty() ? "（返回内容为空）" : content).append("\n\n");
            String finish = Json.str(choices.get(0), "finish_reason", "");
            if (!finish.isEmpty()) b.append("finish_reason: ").append(finish).append('\n');
        } else {
            b.append("响应中没有 choices 字段，原文：\n\n");
            b.append(abbrev(d.toString(), 800)).append('\n');
        }
        String actualModel = Json.str(d, "model", "");
        if (!actualModel.isEmpty()) b.append("model: ").append(actualModel).append('\n');

        Map<String, Object> usage = Json.map(d, "usage");
        if (usage != null) {
            b.append("tokens: ").append(Json.num(usage, "prompt_tokens", 0))
                .append(" + ").append(Json.num(usage, "completion_tokens", 0))
                .append(" = ").append(Json.num(usage, "total_tokens", 0)).append('\n');
        }
        b.append("耗时: ").append(cost).append("ms");
        return b.toString().trim();
    }

    /**
     * exportLogsCsv 把当前日志流导出为 CSV（2.58 引入，2.93 改保存方式）。
     *
     * ★ 2.93 修的是一个**从上线起就没生效过**的功能：
     *
     * 旧实现写文件后用 `Uri.fromFile(f)` + ACTION_SEND 分享，外面套
     * `catch (Throwable ignore) { }`。而：
     *   ① Android 7+ 上 Uri.fromFile 抛 FileUriExposedException
     *      （必须用 FileProvider 的 content:// URI）；
     *   ② 本 App 的 manifest 里**根本没有 FileProvider 声明**，也没有 res/xml/ 目录。
     *
     * 结果：分享弹窗从来没出来过，异常被静默吞掉，用户只看到一句
     * 「已导出：xxx.csv」却找不到文件（它在 getExternalCacheDir() 里，
     * 普通文件管理器不容易翻到）。
     *
     * 修法与账号凭证导出保持一致：走 SAF 的 ACTION_CREATE_DOCUMENT，
     * 由系统文件选择器给写入目标 —— 不需要任何存储权限，也不需要 FileProvider，
     * 且位置由用户决定（可直接存到下载目录）。
     */
    private void exportLogsCsv() {
        String text = logView == null ? "" : logView.getText().toString();
        if (text == null || text.trim().isEmpty()) {
            toast("日志为空，无可导出");
            return;
        }
        // 先在内存里拼好 CSV，再让用户选位置 —— 拼装不会失败，
        // 选位置之后只剩一次写操作，失败面更小。
        StringBuilder sb = new StringBuilder("time,channel,message\n");
        for (String line : text.split("\n")) {
            // 粗略解析：前 8 字符时间 + [频道] + 其余
            String time = "", ch = "", msg = line;
            java.util.regex.Matcher m = java.util.regex.Pattern
                .compile("^(\\d{2}:\\d{2}:\\d{2})\\s*\\[([^\\]]*)\\]\\s*(.*)$").matcher(line);
            if (m.matches()) {
                time = m.group(1); ch = m.group(2); msg = m.group(3);
            }
            sb.append(csv(time)).append(',').append(csv(ch)).append(',').append(csv(msg)).append('\n');
        }
        pendingLogsCsv = sb.toString();
        try {
            String ts = new java.text.SimpleDateFormat("yyyyMMdd-HHmmss",
                java.util.Locale.US).format(new java.util.Date());
            android.content.Intent i = new android.content.Intent(
                android.content.Intent.ACTION_CREATE_DOCUMENT);
            i.addCategory(android.content.Intent.CATEGORY_OPENABLE);
            i.setType("text/csv");
            i.putExtra(android.content.Intent.EXTRA_TITLE, "wb2hub-logs-" + ts + ".csv");
            host.startActivityForResult(i, MainActivity.REQ_SAVE_LOG_CSV);
        } catch (Throwable t) {
            pendingLogsCsv = null;
            toast("无法打开文件选择器：" + t.getClass().getSimpleName());
        }
    }

    /** pendingLogsCsv 等待写入文件的 CSV 内容（onActivityResult 里消费）。 */
    private String pendingLogsCsv;

    /**
     * finishSaveLogsCsv 由 MainActivity 在 onActivityResult 里回调（2.93）。
     *
     * @param uri 写入目标；null 表示用户取消
     */
    public void finishSaveLogsCsv(android.net.Uri uri) {
        final String body = pendingLogsCsv;
        pendingLogsCsv = null;
        if (body == null) return;
        if (uri == null) {
            // 取消不报错、也不假装成功。旧实现在这里会打印「已导出」，
            // 那个提示是假的 —— 用户根本没拿到文件。
            toast("已取消导出");
            return;
        }
        try {
            java.io.OutputStream os = ctx.getContentResolver().openOutputStream(uri);
            if (os == null) throw new java.io.IOException("openOutputStream 返回 null");
            os.write(body.getBytes("UTF-8"));
            os.flush();
            os.close();
        } catch (Throwable t) {
            toast("写入失败：" + t.getClass().getSimpleName());
            return;
        }
        toast("日志已导出");
    }

    /** csv 字段转义（含分隔符/引号/换行时整体加引号并转义内部引号）。 */
    private static String csv(String s) {
        if (s == null) return "";
        if (s.contains(",") || s.contains("\"") || s.contains("\n")) {
            return "\"" + s.replace("\"", "\"\"") + "\"";
        }
        return s;
    }

    private void listModels() {
        resultView.setTextColor(Design.TEXT_SECONDARY());
        resultView.setText("拉取模型列表…");
        Bg.run(host, "models", () -> api.models(), (d, err) -> {
            if (err != null) {
                resultView.setTextColor(Design.DANGER());
                resultView.setText("失败：" + DashboardPage.messageOf(err));
                return;
            }
            List<Map<String, Object>> data = Json.arrOfMaps(d, "data");
            resultView.setTextColor(Design.TEXT_PRIMARY());
            if (data.isEmpty()) {
                resultView.setText("网关返回了空的模型列表。");
                return;
            }
            renderModelChips(data);
            resultView.setText(renderModelCatalog(data));
        });
    }

    /**
     * renderModelCatalog 把模型列表渲染成**按域分组的富信息文本**（2.49「模型广场」）。
     *
     * 为什么不再只列 id：/v1/models 早已下发全套规格
     * （context_length / max_output_tokens / credit_rate|credits / supports_* / vendor），
     * 但面板只打了裸 id —— 用户无法回答"哪个模型上下文大、哪个便宜、哪个支持图片"。
     * 这里把每条压成一行：可读名 + 上下文 + 输出上限 + 积分倍率 + 能力徽章，
     * 按域分组，选型一目了然。
     *
     * 纯文本（等宽字体）而非卡片：本页已有可点的药丸行做"快捷填入"，此处定位是
     * **信息总览**（可长按复制整段发给人看），故密度优先、不强求点击。
     */
    private String renderModelCatalog(List<Map<String, Object>> data) {
        String[] prefixes = {"cn:", "global:", "codearts:", "trae:", "qoder:", "qoder-intl:",
                "minimax:", "monkeycode:", "monkeycode-intl:"};
        StringBuilder b = new StringBuilder();
        b.append("共 ").append(data.size()).append(" 个模型\n");
        for (String prefix : prefixes) {
            String realm = prefix.substring(0, prefix.length() - 1);
            List<Map<String, Object>> group = new ArrayList<>();
            for (Map<String, Object> m : data) {
                if (Json.str(m, "id", "").startsWith(prefix)) group.add(m);
            }
            if (group.isEmpty()) continue;
            // 排序（2.50 实用增强）：同域内按上下文长度降序 —— 选型时最关心"哪个上下文大"。
            group.sort((x, y) -> Long.compare(
                Json.num(y, "context_length", 0), Json.num(x, "context_length", 0)));
            b.append("\n■ ").append(Design.realmLabel(realm))
                .append(" · ").append(group.size()).append(" 个\n");
            for (Map<String, Object> m : group) {
                String id = Json.str(m, "id", "?");
                String label = modelChipLabel(m, id);
                b.append("  ").append(label);
                String spec = modelSpecLine(m);
                if (!spec.isEmpty()) b.append("\n      ").append(spec);
                b.append('\n');
            }
        }
        return b.toString().trim();
    }

    /**
     * modelSpecLine 汇总单模型的规格行：上下文 / 输出上限 / 积分倍率 / 能力徽章。
     * 缺失字段一律省略（不编造）——上游没下发就不显示。
     */
    private String modelSpecLine(Map<String, Object> m) {
        List<String> parts = new ArrayList<>();
        long ctxLen = Json.num(m, "context_length", 0);
        if (ctxLen > 0) parts.add("上下文 " + fmtTokens(ctxLen));
        long out = Json.num(m, "max_output_tokens", 0);
        if (out > 0) parts.add("输出 " + fmtTokens(out));
        String rate = modelRate(m);
        if (!rate.isEmpty()) parts.add(rate);
        StringBuilder cap = new StringBuilder();
        if (Json.bool(m, "supports_images", false)) cap.append("图");
        if (Json.bool(m, "supports_reasoning", false)) cap.append("推");
        if (Json.bool(m, "supports_tool_call", false)) cap.append("工");
        if (cap.length() > 0) parts.add(cap.toString());
        // ★ 不显示 vendor（2.58）：上游给的是 "f"/"e" 这类内部单字母代号，无意义。
        return String.join(" · ", parts);
    }

    /**
     * modelRate 统一的"积分倍率"展示：
     *   - Qoder：credit_rate（数字；0 表示免费）；
     *   - cn/global：credits（字符串 "x0.05" 形态）。
     * 都没有则空串（不显示）。
     */
    private String modelRate(Map<String, Object> m) {
        if (m.containsKey("credit_rate")) {
            double r = Json.dbl(m, "credit_rate", 0);
            return r <= 0 ? "免费" : "×" + trimNum(r);
        }
        String cr = Json.str(m, "credits", "");
        cr = cr == null ? "" : cr.trim();
        if (cr.isEmpty()) return "";
        // "x0.05 credits" → "×0.05"
        cr = cr.replaceFirst("^[xX]", "×").replaceAll("\\s*credits?$", "");
        return cr;
    }

    /** fmtTokens 令牌数人类可读：200000→200K，1000000→1M。 */
    private static String fmtTokens(long n) {
        if (n >= 1000000) return trimNum(n / 1000000.0) + "M";
        if (n >= 1000) return trimNum(n / 1000.0) + "K";
        return Long.toString(n);
    }

    /** trimNum 去掉多余小数：0.5→"0.5"，1.0→"1"，0.05→"0.05"。 */
    private static String trimNum(double v) {
        if (v == Math.floor(v) && !Double.isInfinite(v)) return Long.toString((long) v);
        String s = String.format(java.util.Locale.US, "%.2f", v);
        // 去尾零
        while (s.contains(".") && (s.endsWith("0"))) s = s.substring(0, s.length() - 1);
        if (s.endsWith(".")) s = s.substring(0, s.length() - 1);
        return s;
    }

    /** renderModelChips 把模型列表渲染成可点的药丸（点一下填入输入框）。
     *
     * ★ 用 Ui.FlowLayout 而非横向 LinearLayout（2.43 修"上游之间间隔太大"）：
     * 横向 LinearLayout 放不下的末尾药丸会被压窄、文字在**胶囊内部**折成两行，
     * 把整行撑高两倍 —— 各域行高参差、行间出现大片空白。FlowLayout 真正换行，
     * 药丸永远单行、行距均匀。
     *
     * ★ 药丸显示**可读名**（上游 name 字段）而非裸 id（2.43 修"Qoder 模型名可读性"）：
     * Qoder 的 id 形如 `qmodel_38max` / `qfmodel`，人根本读不出是哪个模型；上游在
     * `/v1/models` 里给了 `name`（`Qwen3.8-Max` / `Qwen3.8-Flash`）。优先显示 name，
     * 缺失才回落剥前缀的 id。点击仍填入**完整 id**（前缀决定上游，不能丢）。
     */
    private void renderModelChips(List<Map<String, Object>> models) {
        modelChips.removeAllViews();
        // 按前缀分组展示，每组一个流式块（域徽章 + 若干可读名药丸），符合"前缀决定上游"。
        // ★ 必须列全**全部 5 域**：漏掉的域在这页"整段消失"，用户会以为网关
        // 不支持它（2026-10 实测反馈：只列 3 域时 Trae/Qoder 的模型行不见了）。
        String[] prefixes = {"cn:", "global:", "codearts:", "trae:", "qoder:", "qoder-intl:",
                "minimax:", "monkeycode:", "monkeycode-intl:"};
        for (String prefix : prefixes) {
            List<Map<String, Object>> group = new ArrayList<>();
            for (Map<String, Object> m : models) {
                String id = Json.str(m, "id", "");
                if (id.startsWith(prefix)) group.add(m);
            }
            if (group.isEmpty()) continue;

            // 每域一个块：第一行是域徽章，其后是药丸（FlowLayout 自动换行）。
            LinearLayout block = Ui.column(ctx);
            block.setPadding(0, Ui.dp(ctx, 3f), 0, Ui.dp(ctx, 3f));
            TextView tag = Ui.badge(ctx, Design.realmLabel(prefix.substring(0, prefix.length() - 1)),
                Design.realmColor(prefix.substring(0, prefix.length() - 1)));
            block.addView(tag);

            Ui.FlowLayout flow = new Ui.FlowLayout(ctx);
            LinearLayout.LayoutParams flp = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT);
            flp.topMargin = Ui.dp(ctx, 6f);
            flow.setLayoutParams(flp);
            // 每域最多列 4 个：手机上排不下更多，且用户通常只需要一个能用的例子。
            int shown = 0;
            for (Map<String, Object> m : group) {
                if (shown++ >= 6) break;
                final String id = Json.str(m, "id", "");
                String label = modelChipLabel(m, id);
                // 药丸上附上下文（有则附）：点选前就能比较"哪个上下文大"。
                long ctxLen = Json.num(m, "context_length", 0);
                String text = ctxLen > 0 ? label + " " + fmtTokens(ctxLen) : label;
                TextView chip = Ui.text(ctx, text, Design.FS_MICRO, Design.TEXT_SECONDARY());
                chip.setPadding(Ui.dp(ctx, 9f), Ui.dp(ctx, 5f), Ui.dp(ctx, 9f), Ui.dp(ctx, 5f));
                chip.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_PILL,
                    Design.GLASS_STROKE(), Design.STROKE_HAIR, ctx));
                chip.setSingleLine(true);          // 药丸内绝不折行
                chip.setEllipsize(android.text.TextUtils.TruncateAt.END);
                chip.setMaxWidth(Ui.dp(ctx, 170f)); // 超长名截断，避免单个药丸独占一行
                chip.setOnClickListener(v -> modelBox.setText(id));
                flow.addView(chip);
            }
            block.addView(flow);
            modelChips.addView(block);
        }
    }

    /** modelChipLabel 药丸上显示的文本：优先上游可读名，缺失回落剥前缀 id。 */
    private String modelChipLabel(Map<String, Object> m, String id) {
        String name = Json.str(m, "name", "");
        name = name == null ? "" : name.trim();
        if (!name.isEmpty()) return name;
        return stripPrefix(id);
    }

    private static String stripPrefix(String id) {
        int i = id.indexOf(':');
        return i > 0 ? id.substring(i + 1) : id;
    }

    private void showStats() {
        resultView.setTextColor(Design.TEXT_SECONDARY());
        resultView.setText("读取统计…");
        Bg.run(host, "stats", () -> api.stats(), (d, err) -> {
            if (err != null) {
                resultView.setTextColor(Design.DANGER());
                resultView.setText("失败：" + DashboardPage.messageOf(err));
                return;
            }
            resultView.setTextColor(Design.TEXT_PRIMARY());
            resultView.setText(prettyMap(d));
            renderHeartbeat(d);
        });
    }

    /**
     * renderHeartbeat 从 /v1/stats 里取出 heartbeat（0/1 序列）并画成 "|||||" 条形。
     *
     * 数据结构（2.54 新增）：
     *   data.total.heartbeat      主用模型最近 N 次请求（1=成功）
     *   data.total.heartbeat_miss 同长（1=传输中断/无结论，画灰而非红）
     *   data.models[].heartbeat   每模型各自的心跳（此处按模型分别画一行）
     */
    private void renderHeartbeat(Map<String, Object> d) {
        if (heartbeatBox == null) return;
        heartbeatBox.removeAllViews();
        // total 行
        Map<String, Object> total = Json.map(d, "total");
        List<Integer> beats = intList(total, "heartbeat");
        if (beats.isEmpty()) {
            heartbeatBox.setVisibility(View.GONE);
            return;
        }
        heartbeatBox.setVisibility(View.VISIBLE);
        LinearLayout head = Ui.row(ctx);
        head.addView(Ui.micro(ctx, "最近请求心跳（旧 → 新）"));
        head.addView(Ui.spacer(ctx));
        // 图例
        head.addView(legendDot("成功", Design.OK()));
        head.addView(Ui.gap(ctx, 6f));
        head.addView(legendDot("失败", Design.DANGER()));
        head.addView(Ui.gap(ctx, 6f));
        head.addView(legendDot("中断", Design.MUTED()));
        heartbeatBox.addView(head);
        heartbeatBox.addView(Ui.gap(ctx, 4f));
        AndroidHeartbeatRow(total);

        // 各模型一行（最多 8 个，按请求数已排序）。
        List<Map<String, Object>> models = Json.arrOfMaps(d, "models");
        int shown = 0;
        for (Map<String, Object> m : models) {
            if (shown++ >= 8) break;
            List<Integer> mb = intList(m, "heartbeat");
            if (mb.isEmpty()) continue;
            heartbeatBox.addView(Ui.gap(ctx, 6f));
            TextView name = Ui.micro(ctx, Json.str(m, "model", "?"));
            heartbeatBox.addView(name);
            AndroidHeartbeatRow(m);
        }
    }

    /** AndroidHeartbeatRow 画一个模型（或 total）的心跳条。 */
    private void AndroidHeartbeatRow(Map<String, Object> src) {
        HeartbeatView hv = new HeartbeatView(ctx);
        hv.setData(intList(src, "heartbeat"), intList(src, "heartbeat_miss"));
        LinearLayout.LayoutParams lp = Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT,
            ViewGroup.LayoutParams.WRAP_CONTENT);
        lp.topMargin = Ui.dp(ctx, 3f);
        hv.setLayoutParams(lp);
        heartbeatBox.addView(hv);
    }

    /** legendDot 一个小圆点 + 文字（心跳图例）。 */
    private View legendDot(String label, int color) {
        LinearLayout r = Ui.row(ctx);
        View dot = new View(ctx);
        dot.setBackground(Ui.solid(color, Design.RADIUS_PILL, ctx));
        r.addView(dot, Ui.lp(Ui.dp(ctx, 7f), Ui.dp(ctx, 7f)));
        r.addView(Ui.gap(ctx, 3f));
        r.addView(Ui.micro(ctx, label));
        return r;
    }

    /** intList 取数字数组为 List&lt;Integer&gt;（元素非数则记 0），兼容 JSON 解析出的 Double。 */
    private static List<Integer> intList(Map<String, Object> m, String key) {
        List<Integer> out = new ArrayList<>();
        if (m == null) return out;
        Object v = m.get(key);
        if (!(v instanceof List)) return out;
        for (Object o : (List<?>) v) {
            if (o instanceof Number) out.add(((Number) o).intValue());
            else out.add(0);
        }
        return out;
    }

    // ── 暴露说明卡 ──────────────────────────────────────────────────────────

    private View exposureCard(Context c) {
        LinearLayout card = Ui.card(c);
        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, "对外暴露"));
        head.addView(Ui.spacer(c));
        head.addView(Ui.badge(c, "局域网 / 公网", Design.INFO()));
        card.addView(head);

        TextView body = Ui.text(c, "", Design.FS_SMALL, Design.TEXT_SECONDARY());
        body.setLineSpacing(Ui.dp(c, 3f), 1f);
        body.setPadding(0, Ui.dp(c, Design.GAP_SM), 0, 0);
        body.setText("· 局域网：把「设置 → 监听地址」改成 0.0.0.0:" + api.port()
            + "，同一 WiFi 的设备即可用 http://<本机IP>:" + api.port() + " 调用，"
            + "总览页的接入地址卡片会给出可用地址与密钥。\n\n"
            + "· 公网：需要隧道（如 cloudflared / frp）把本地端口映射出去。"
            + "本版本未内置隧道进程，请自行部署后把隧道的本地目标指向 127.0.0.1:"
            + api.port() + "。\n\n"
            + "· 安全：暴露到公网前务必在「设置」页轮换密钥，并确认密钥未泄露。"
            + "网关只做 Bearer 鉴权，没有任何额外的访问控制。");
        card.addView(body);
        return card;
    }

    // ── 日志卡 ──────────────────────────────────────────────────────────────

    private View logCard(Context c) {
        LinearLayout card = Ui.card(c);
        card.setPadding(Ui.dp(c, 14f), Ui.dp(c, 14f), Ui.dp(c, 14f), Ui.dp(c, 14f));

        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, "日志流"));
        head.addView(Ui.spacer(c));
        TextView clear = Ui.micro(c, "清空");
        clear.setPadding(Ui.dp(c, 8f), Ui.dp(c, 4f), Ui.dp(c, 8f), Ui.dp(c, 4f));
        clear.setOnClickListener(v -> {
            logBuf.setLength(0);
            // 光标不重置：清空只是本地视图操作，重新拉历史会再次灌满。
            logView.setText("");
        });
        head.addView(clear);
        // 「导出 CSV」（2.58）：把当前日志流写成一个 CSV 文件，便于离线分析/分享。
        TextView export = Ui.micro(c, "导出CSV");
        export.setPadding(Ui.dp(c, 8f), Ui.dp(c, 4f), Ui.dp(c, 8f), Ui.dp(c, 4f));
        export.setOnClickListener(v -> exportLogsCsv());
        head.addView(export);
        card.addView(head);

        LinearLayout tabs = Ui.row(c);
        tabs.setPadding(0, Ui.dp(c, Design.GAP_SM), 0, Ui.dp(c, Design.GAP_SM));
        addLogTab(c, tabs, "all", "全部");
        addLogTab(c, tabs, "chat", "对话");
        addLogTab(c, tabs, "task", "任务");
        addLogTab(c, tabs, "sys", "系统");
        card.addView(tabs);

        // 日志视图**不设 setTextIsSelectable**。
        //
        // ★ 这是"日志流滑不动"的真凶：TextView 开了文本可选后会装上
        // ArrowKeyMovementMethod，并返回 clickable/longClickable/focusable 全 true，
        // 它会消费掉落到自己身上的触摸事件 —— 手指在日志上划时，事件被 TextView
        // 拿去当"拖选文本"，外层 logScroll 的 onTouchEvent 收不到，永远滚不动。
        // 只有从日志区边缘（或极短促的滑动被判成 fling）才有机会漏给外层。
        // 想复制日志改用右下角的「⧉ 复制」按钮，长按复制依旧保留（见下）。
        logView = Ui.text(c, "等待日志…", Design.FS_MICRO, Design.TEXT_SECONDARY());
        logView.setTypeface(Typeface.MONOSPACE);
        logView.setLineSpacing(Ui.dp(c, 2f), 1f);
        logView.setBackground(Ui.solid(Design.CODE_BG(), 12f, c));
        logView.setPadding(Ui.dp(c, 10f), Ui.dp(c, 10f), Ui.dp(c, 10f), Ui.dp(c, 10f));

        // 长按整段复制：既保留"能复制"这个能力，又不抢占滚动手势。
        logView.setOnLongClickListener(v -> {
            ClipboardManager cm = (ClipboardManager) c.getSystemService(Context.CLIPBOARD_SERVICE);
            if (cm != null) {
                cm.setPrimaryClip(ClipData.newPlainText("wb2hub-log", logView.getText()));
                toast("日志已复制（" + logView.getText().length() + " 字）");
            }
            return true;
        });

        logScroll = new ScrollView(c);
        logScroll.addView(logView);
        logScroll.setBackground(Ui.solid(Design.CODE_BG(), 12f, c));
        // ★ 内层也关掉边缘拉伸（2.43 修"滚到底回弹"）：日志区是**可滚动的内层**，
        // 拉到底时默认的 overscroll 光效/回弹会先把它拉出合法区间再弹回 —— 用户在
        // 页面底部继续上滑时尤其明显。原先只给外层设了，漏了内层这一处。
        logScroll.setOverScrollMode(View.OVER_SCROLL_NEVER);

        // ★ 高度改为**跟随内容**（WRAP_CONTENT）+ 上限，而不是写死 300dp。
        //
        // 写死高度的坏处：日志满屏（40KB 缓冲 ≈ 几百行）时，300dp 的滚动区里
        // 每次轮询(2s)都会把视图重新钉到底部，用户刚往上翻两行就被拽回最新一行 ——
        // 手感就是"只能看到最新的部分"。
        // 改成跟随内容后，日志本身成为**外层页面**的一部分，由外层 ScrollView
        // 统一滚动：手指划屏幕就能自在上翻，2 秒一次的刷新也不会再把视口拽走
        // （见下方 logAutoScroll 说明）。
        // 上限 cap 是防"日志把整页撑得老长"——超出部分仍在内部滚动。
        // 用 post 拿父容器高度算上限：测量前拿不到屏高，写死值在小屏上会超出。
        final ScrollView scroll = logScroll;
        scroll.setFillViewport(false);
        LinearLayout.LayoutParams slp = Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT,
            ViewGroup.LayoutParams.WRAP_CONTENT);
        scroll.setLayoutParams(slp);
        scroll.post(() -> {
            int cap = Ui.dp(c, 420f);
            View parent = (View) scroll.getParent();
            if (parent != null && parent.getHeight() > 0) {
                cap = Math.min(cap, (int) (parent.getHeight() * 0.62f));
            }
            ViewGroup.LayoutParams p = scroll.getLayoutParams();
            p.height = cap;   // 有上限的 wrap：内容矮就矮，高就封顶
            scroll.setLayoutParams(p);
        });
        card.addView(logScroll);

        // 提示条 + 「跳到最新」按钮。
        //
        // 用户往上翻看历史时自动跟随会暂停（logAutoScroll=false），但光"不跟随"
        // 用户不知道怎么能回来。给一条明确的回程：点一下即恢复跟随并滚到底。
        // 未暂停时整条隐藏，不占地方。
        LinearLayout foot = Ui.row(c);
        foot.setGravity(Gravity.END | Gravity.CENTER_VERTICAL);
        foot.setPadding(0, Ui.dp(c, 6f), 0, 0);
        TextView hint = Ui.text(c, "已暂停自动跟随", Design.FS_MICRO, Design.TEXT_TERTIARY());
        TextView jump = Ui.text(c, "跳到最新 ↓", Design.FS_MICRO, Design.ACCENT());
        jump.setPadding(Ui.dp(c, 10f), Ui.dp(c, 4f), Ui.dp(c, 10f), Ui.dp(c, 4f));
        jump.setOnClickListener(v -> {
            logAutoScroll = true;
            innerAtBottom = true;
            outerAtBottom = true;
            // 用户主动点了"跳到最新"，这是明确的意图，不该被手势守卫拦下。
            logTouching = false;
            // ★ 这里**不能**用 try { post(...) } finally { suppress = false }。
            //
            // post 是异步的：finally 在 post 返回时（几乎立刻）就执行了，而真正
            // 的滚动发生在**之后**的消息循环里 —— 标志在执行滚动的那个时刻早已
            // 复位。也就是说原写法让 suppressScrollEvents 事实上从未生效过，
            // 屏蔽形同虚设：fullScroll 引发 onScrollChange → 误判成"用户意图"
            // → 覆盖 logAutoScroll，于是用户刚点的"跳到最新"被自己触发的事件
            // 撤销，表现就是点了没跟到底/一闪又弹回。
            //
            // 正确做法：由滚动动作**自己**在结束时复位。用 post 的好处是
            // 此时 setText/layout 已跑完，fullScroll 不会被随后的 layout 覆盖。
            suppressScrollEvents = true;
            if (outerScroll != null) {
                outerScroll.post(() -> {
                    outerScroll.fullScroll(View.FOCUS_DOWN);
                    suppressScrollEvents = false;
                });
            } else {
                suppressScrollEvents = false;
            }
            logScroll.post(() -> logScroll.fullScroll(View.FOCUS_DOWN));
            syncFollowFoot();
        });
        foot.addView(hint);
        foot.addView(Ui.gap(c, 8f));
        foot.addView(jump);
        foot.setVisibility(View.GONE);
        logFollowFoot = foot;
        card.addView(foot);

        logScroll.setOnScrollChangeListener((v, sx, sy, osx, osy) -> {
            // ★ 程序自己触发的滚动不该改写"用户是否在看尾部"这个判断。
            //
            // 轮询跟随 / 「跳到最新」都会调 fullScroll，这同样会回调到本监听器。
            // 若不加区分，程序滚到底 → 判定 atBottom=true → logAutoScroll=true →
            // 下一轮又跟随……形成闭环，把用户"已经往上翻"的意图悄悄覆盖掉
            // （下一次新日志一来就把视口拽回底部，用户感觉"它一直在跟我抢"）。
            if (suppressScrollEvents) return;
            ScrollView inner = (ScrollView) v;
            int max = 0;
            View child = inner.getChildAt(0);
            if (child != null) max = Math.max(0, child.getHeight() - inner.getHeight());
            innerAtBottom = max <= 0 || sy >= max - Ui.dp(c, 24f);
            syncFollowFoot();
        });

        // ★ 嵌套滚动的触摸仲裁（第二版）。
        //
        // 第一版的三处缺陷，导致「日志还是不能滑 / 回弹」：
        //
        //   ① 闸下得太晚：只在 ACTION_MOVE 里调 requestDisallowInterceptTouchEvent。
        //      但父 ScrollView 在 DOWN 之后的**第一个 MOVE 就完成了拦截判定**，
        //      此时才请求已经晚了 —— 手势早已被父层吃掉。
        //      → 现在 ACTION_DOWN 立即上闸（logBarrierArmed），MOVE 只做维护。
        //
        //   ② 归属每帧重算：每次 MOVE 都用当时的边缘状态重新决定谁滚。
        //      而边缘状态本身会被这次决定改变（交父层→父层动了→内层又不在底了→
        //      抢回来…），于是两个滚动区互相撕扯，表现就是"划一下弹回去"。
        //      → 现在 DOWN 时锁定归属（logDragOwner），整个手势内不再改变。
        //
        //   ③ 边缘判定零容差：用 sy >= max 严格比较，而滚动是逐像素的，
        //      手指还没抬起来时 sy 常常差 1~2px，于是"到底了"永远不成立，
        //      手势永远交不还给父层、页面就翻不动。
        //      → 现在留 EDGE_SLOP 容差，且 max<=0（内容不足一屏）时直接视为
        //        两端都到边，避免把"根本不能滚"误判成"能滚但没到底"。
        //
        // 另有一个必须改的细节：监听器返回 false。原实现指望"不消费事件 →
        // 交给 ScrollView 自己滚"，但 DOWN 返回 false 后，若内层 View 自身不可点击，
        // 后续 MOVE/UP 可能**不再派发给它**，仲裁自然时断时续。
        // 现在 DOWN 返回 true 拿到手势所有权（滚动手感仍由 ScrollView 的
        // onTouchEvent 正常提供，我们只是不改写它），MOVE/UP 也返回 true。
        logScroll.setOnTouchListener((v, event) -> {
            // ★ 父层必须逐级上找到**外层页面 ScrollView**，不能取 getParent()。
            //
            // 视图层级是： outerScroll(页面)
            //                └ LinearLayout col
            //                    └ LinearLayout card   ← logScroll 的直接父
            //                        └ ScrollView logScroll
            // logScroll.getParent() 拿到的是 card（一个 LinearLayout），对一个
            // LinearLayout 调 requestDisallowInterceptTouchEvent 完全无效 ——
            // 真正会拦截纵向手势的是更上面那层 outerScroll。之前"仲裁写了但不生效"
            // 的根因就在这里：闸关在了一扇不是门的墙上。
            ViewParent barrier = v.getParent();
            while (barrier != null && !(barrier instanceof ScrollView)) {
                barrier = barrier.getParent();
            }
            switch (event.getActionMasked()) {
                case MotionEvent.ACTION_DOWN: {
                    touchAnchorY = event.getRawY();
                    logTouching = true;   // 见 logTouching 注释：手势期间禁止程序滚动
                    ScrollView inner = (ScrollView) v;
                    int sy = inner.getScrollY();
                    View ch = inner.getChildAt(0);
                    int max = ch == null ? 0 : Math.max(0, ch.getHeight() - inner.getHeight());
                    // 内容不足一屏（max<=0）→ 内层无处可滚，直接让父层接管。
                    boolean noRoom = max <= 0;
                    boolean atTop = noRoom || sy <= EDGE_SLOP;
                    boolean atBottom = noRoom || sy >= max - EDGE_SLOP;
                    // 交互式（非惯性）拖动阶段，趋势比位置更可靠：DOWN 时先假定
                    // 用户想滚内层；只有内层已经贴在某一端时，才把归属交给父层。
                    // 更细的方向判定留到第一次 MOVE（那时才拿得到真实 dy）。
                    logDragOwner = !(atTop && atBottom);   // 两端都贴 = 无处可滚 → 交父层
                    logBarrierArmed = false;
                    break;
                }
                case MotionEvent.ACTION_MOVE: {
                    float dy = event.getRawY() - touchAnchorY;
                    // 首次有明确位移时，用**方向 + 该方向的边缘**最终确定归属。
                    // 之后本手势内不再重算（见 logDragOwner 注释）。
                    if (Math.abs(dy) > EDGE_SLOP && !logBarrierArmed) {
                        ScrollView inner = (ScrollView) v;
                        int sy = inner.getScrollY();
                        View ch = inner.getChildAt(0);
                        int max = ch == null ? 0 : Math.max(0, ch.getHeight() - inner.getHeight());
                        boolean canScrollUp = sy > EDGE_SLOP;                 // 还能往上翻（看更早）
                        boolean canScrollDown = sy < max - EDGE_SLOP;         // 还能往下翻（看更新）
                        // getRawY 向下增大：手指下拖 dy>0 = 内容上移 = 想看更早的内容。
                        boolean wantEarlier = dy > 0;
                        logDragOwner = wantEarlier ? canScrollUp : canScrollDown;
                        logBarrierArmed = true;
                        // ★ 关键：一旦判定内层要滚，必须**立刻**把闸关上并保持，
                        // 否则父层会在下一帧拦截掉这个手势。
                        if (barrier != null) {
                            barrier.requestDisallowInterceptTouchEvent(logDragOwner);
                        }
                        touchAnchorY = event.getRawY();
                    }
                    break;
                }
                case MotionEvent.ACTION_UP:
                case MotionEvent.ACTION_CANCEL: {
                    // 松手复位，避免把父层永久锁死（否则整个页面再也翻不动）。
                    if (barrier != null) {
                        barrier.requestDisallowInterceptTouchEvent(false);
                    }
                    logTouching = false;
                    logDragOwner = true;
                    logBarrierArmed = false;
                    // ★ 松手后按**当时**的实际位置重算一次跟随状态。
                    //
                    // 手势期间我们刻意冻结了跟随判定（见 logTouching）。若不在这里
                    // 补算，用户松手后 logAutoScroll 仍停在手势前的旧值：他明明已经
                    // 翻到历史里，下一条日志一来视口还是会被拽到底 —— 也就是
                    // "翻了半天白翻"。这里补算一次，把控制权如实交还给用户的位置。
                    syncFollowFoot();
                    break;
                }
                default:
                    break;
            }
            return true;   // 见上：必须拿到手势所有权，否则后续 MOVE 不再派发到本监听器
        });

        return card;
    }

    /**
     * syncFollowFoot 依据当前跟随状态刷新底部提示条。
     *
     * ★ 这里同时负责**合成** logAutoScroll，而不是让两个滚动区各自写它。
     *
     * 判据是「两个滚动区**都**在底部」才算正在看最新：
     *   · 只看内层 —— 用户把外层页面滚上去看诊断项时，新日志一来外层又会被拉到底；
     *   · 只看外层 —— 内层日志框封顶后自己也能滚，用户在内层往上翻时同样会被拽回。
     * 两者都到底，才是无歧义的"正盯着日志尾部"；否则暂停跟随，由「跳到最新 ↓」回程。
     *
     * 以前这段合成写在滚动监听器里，而两个监听器用的是**同一份** innerAtBottom /
     * outerAtBottom，谁后触发谁覆盖，判定结果随机抖动。现在统一在这里算，
     * 监听器只负责更新各自那一位。
     */
    private void syncFollowFoot() {
        logAutoScroll = innerAtBottom && outerAtBottom;
        if (logFollowFoot != null) {
            logFollowFoot.setVisibility(logAutoScroll ? View.GONE : View.VISIBLE);
        }
    }

    private void addLogTab(Context c, LinearLayout row, final String key, String label) {
        final TextView tab = Ui.text(c, label, Design.FS_MICRO,
            "all".equals(key) ? Design.TEXT_ON_ACCENT() : Design.TEXT_SECONDARY());
        tab.setTag(key);
        tab.setPadding(Ui.dp(c, 11f), Ui.dp(c, 6f), Ui.dp(c, 11f), Ui.dp(c, 6f));
        tab.setGravity(Gravity.CENTER);
        paintTab(c, tab, "all".equals(key));
        tab.setOnClickListener(v -> {
            logChannel = key;
            for (int i = 0; i < row.getChildCount(); i++) {
                View child = row.getChildAt(i);
                if (child instanceof TextView) {
                    TextView t = (TextView) child;
                    paintTab(c, t, key.equals(String.valueOf(t.getTag())));
                }
            }
            // 切频道重建缓冲区：跨频道的行混在一起没有可读性。
            // logGen 自增使在飞的旧频道请求作废（Bg 无法取消已发出的请求）。
            logGen++;
            logBuf.setLength(0);
            logView.setText("切换频道，重新拉取…");
            logView.setTextColor(Design.TEXT_SECONDARY());
            logCursor = 0;
        });
        row.addView(tab);
        row.addView(Ui.gap(c, 6f));
    }

    private void paintTab(Context c, TextView t, boolean on) {
        if (on) {
            t.setTextColor(Design.TEXT_ON_ACCENT());
            t.setBackground(Ui.solid(Design.ACCENT(), Design.RADIUS_PILL, c));
        } else {
            t.setTextColor(Design.TEXT_SECONDARY());
            t.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_PILL,
                Design.GLASS_STROKE(), Design.STROKE_HAIR, c));
        }
    }

    // ── 生命周期 ────────────────────────────────────────────────────────────

    @Override
    public void onEnter() {
        if (modelBox.getText().toString().trim().isEmpty()) {
            modelBox.setText(main.defaultModel());
        }
        // 诊断卡跟着日志一起刷新：用户开着这个页面观察时，能看到状态变化过程
        // （比如"重启次数"在涨 = 网关启动即崩），而不只是打开瞬间的一张快照。
        refreshDiag();
        if (logLoop == null) {
            logLoop = new Runnable() {
                @Override
                public void run() {
                    pullLogs();
                    refreshDiag();
                    tick(this, LOG_POLL_MS);
                }
            };
        }
        tick(logLoop, 0);
        Bg.run(host, "modelsChips", () -> api.models(), (d, err) -> {
            if (err == null) renderModelChips(Json.arrOfMaps(d, "data"));
        });
    }

    @Override
    public void onLeave() {
        stopAll();
        logLoop = null;
        // 手势状态复位：离开页面时若手指仍按在日志区（或 ACTION_CANCEL 未送达，
        // 例如系统弹窗抢走焦点），logTouching 会永久停在 true —— 所有程序滚动
        // 被守卫拦下，回来时表现为"日志再也不跟到底"。这里强制清干净。
        logTouching = false;
        // outerTouching 同理：外层触摸守卫若不自复位，一次被抢走的手势会让
        // 外层布局还原永久失效（内容变化后位置不再被抢救 = 回弹复发）。
        outerTouching = false;
        logBarrierArmed = false;
        logDragOwner = true;
        suppressScrollEvents = false;
    }

    /**
     * pullLogs 增量拉日志。
     *
     * 必须带**世代号（logGen）**做丢弃判断，原因：
     * Bg.run 只能对「同 key 且正在飞行中」的请求去重，**不能取消已发出的请求**。
     * 用户切换频道时（all→task）旧频道的请求可能仍在路上，它回来后会把旧频道的
     * 行 append 进**新**频道的缓冲区，并用旧频道的 next 覆盖 logCursor —— 结果是
     * 频道内容混杂、游标错位导致重复或丢行。
     *
     * 切频道时自增 logGen，回调里发现世代不匹配就直接丢弃。
     */
    private void pullLogs() {
        final String ch = logChannel;
        final int since = logCursor;
        final int gen = logGen;
        Bg.run(host, "logs", () -> api.logs(since, ch, LOG_LIMIT), (d, err) -> {
            // 世代已变（用户切了频道）→ 本次结果属于旧频道，整份丢弃。
            if (gen != logGen) return;
            if (err != null) {
                if (logBuf.length() == 0) {
                    setLogText("读取日志失败：" + DashboardPage.messageOf(err), Design.DANGER());
                }
                return;
            }
            logView.setTextColor(Design.TEXT_SECONDARY());
            List<Map<String, Object>> entries = Json.arrOfMaps(d, "entries");
            int next = (int) Json.num(d, "next", since);
            if (entries.isEmpty()) {
                if (logBuf.length() == 0) {
                    setLogText("暂无日志（网关启动后会陆续产生）。", Design.TEXT_SECONDARY());
                }
                logCursor = next;
                return;
            }
            for (Map<String, Object> e : entries) {
                logBuf.append(formatEntry(e)).append('\n');
            }
            if (logBuf.length() > LOG_BUFFER_CAP) {
                logBuf.delete(0, logBuf.length() - LOG_BUFFER_CAP);
            }
            logCursor = next;
            String text = logBuf.toString();
            // ★ 只有内容**真的变了**才 setText。
            //
            // TextView.setText 会触发 requestLayout；上层 col/card 都是 wrap_content，
            // 于是整个外层页面重新测量。外层 ScrollView 在重新布局时会把 scrollY
            // 钳到新的 maxScroll 内，若此刻内容高度因环形裁剪（LOG_BUFFER_CAP）恰好
            // 缩短，scrollY 就会被**从底部直接钳回顶部** —— 用户看到的就是"滑到最底下
            // 突然弹回最顶上"。日志每 2s 刷新一次而多数轮询并没有新行，这个守卫能
            // 把无谓的重新布局从"每 2 秒一次"降到"真有新日志时一次"。
            setLogText(text, Design.TEXT_SECONDARY());
            // 自动跟随到底：**滚外层页面**，不是滚内层日志框。
            //
            // 日志现在是页面的一部分（外层 ScrollView 负责滚动），所以"跟随底部"
            // 等于把外层滚到最后。原先 logScroll.fullScroll(FOCUS_DOWN) 在
            // wrap_content 高度下 maxScroll=0，是个空动作，反而会因为外层不动而
            // 让人以为"卡在最新一行"。
            // logAutoScroll 只由用户手动滚到底时恢复：
            // 用户往上翻看历史时，这里就不动视口，不打断他。
            //
            // ★ logTouching 是必须的守卫：手指还按在日志区上时**绝不**动视口。
            //   否则手指刚按下（logAutoScroll 仍是上一轮的 true），轮询回来就把
            //   视口拽到底，用户往上翻的动作被程序一次次按回去 —— 手感即"回弹"。
            if (logAutoScroll && !logTouching) {
                View p = (View) logScroll.getParent();
                while (p != null && !(p instanceof ScrollView)) p = (View) p.getParent();
                if (p != null) {
                    final ScrollView outer = (ScrollView) p;
                    // post 而非立即执行：setText 触发的布局还没跑完，此刻 fullScroll
                    // 会被随后的 layout 覆盖掉，等于白滚一次。
                    outer.post(() -> {
                        if (logTouching) return;   // 排队期间用户又按下了 → 放弃本次跟随
                        outer.fullScroll(View.FOCUS_DOWN);
                        // ★ 跟随之后立刻把锚点标成"贴底"。
                        //
                        // fullScroll 内部走的是 scrollTo，会回调 onScrollChange 从而
                        // 更新锚点 —— 但那次回调发生在**本次消息之前**排队的其它
                        // layout 之后，顺序不保证。若紧接着的一次布局先跑了，它会拿
                        // 旧锚点（不在底）去还原，把刚滚到底的视口又拽回中间。
                        // 显式写一次锚点，让"我就是要待在底部"这件事无歧义。
                        outerScrollAnchorY = outer.getScrollY();
                        outerScrollAtBottom = true;
                    });
                }
            }
        });
    }

    /** formatEntry 单行日志："14:32:07 [chat] 正文"。 */
    private String formatEntry(Map<String, Object> e) {
        String ts = Json.str(e, "ts", "");
        String ch = Json.str(e, "ch", "");
        String text = Json.str(e, "text", "");
        String time = ts.length() >= 19 ? ts.substring(11, 19) : ts;
        return time + " [" + ch + "] " + text;
    }

    /**
     * setLogText 写入日志文本，内容未变则跳过 setText。
     *
     * 与 setDiagText 同一理由：每次 setText 都会 requestLayout，进而触发外层
     * 重新布局与 scrollY 钳位 —— 那正是"滑到底弹回顶部"的机制。日志每 2 秒
     * 轮询一次，绝大多数轮次没有新行，跳过即可省下这些重布局。
     *
     * 颜色单独判断：getCurrentTextColor 与目标不同才设置，
     * 避免每轮都触发一次 invalidate（对 2 秒轮询同样是无谓开销）。
     */
    private void setLogText(String text, int color) {
        if (logView == null) return;
        if (!text.contentEquals(logView.getText())) {
            logView.setText(text);
        }
        if (logView.getCurrentTextColor() != color) {
            logView.setTextColor(color);
        }
    }

    // ── 工具 ────────────────────────────────────────────────────────────────

    private static String abbrev(String s, int max) {
        if (s == null) return "";
        return s.length() <= max ? s : s.substring(0, max) + "…";
    }

    private static String prettyMap(Map<String, Object> m) {
        StringBuilder b = new StringBuilder();
        for (Map.Entry<String, Object> e : m.entrySet()) {
            b.append(e.getKey()).append(": ").append(abbrev(String.valueOf(e.getValue()), 200))
                .append('\n');
        }
        return b.toString().trim();
    }
}
