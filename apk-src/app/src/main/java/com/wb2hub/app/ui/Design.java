// Design.java — WB2Hub 亮色玻璃拟态设计系统（纯 Android SDK，零第三方依赖）。
//
// 为什么不用 XML 主题而用 Java 常量：本工程的 UI 全部由代码构建（免 Gradle 直编链
// 无法处理复杂 XML 主题继承），把设计令牌集中在这个类里，所有页面共用一个来源，
// 改配色只需改这一处。XML 仅保留颜色定义供系统对话框等系统组件取用。
//
// ★ 2.41 由深色改为**亮色**：底色改为带蓝调的近白渐变，卡片为不透明白 + 极淡描边，
// 强调色/状态色统一调深以保证白底对比度（原来的浅色在白色上会发飘、读不清）。
//
// 视觉规范：
//   - 底色：带蓝调的近白渐变（比纯白有层次，卡片浮在上面才看得出来）
//   - 玻璃卡片：高不透明度白色填充 + 极细深色描边 + 大圆角（模拟纸卡的浮起与投影）
//   - 强调色：靛蓝 #4C6EF5（白底上对比度约 4.9:1，正文与图表线都清晰）
//   - 字号梯度：11/12/13/15/18/28/44，正文 13sp，避免移动端字过小
package com.wb2hub.app.ui;

import android.graphics.Color;

public final class Design {
    private Design() {}

    // ══ 明 / 暗调色板（2.78）══════════════════════════════════════════════════
    //
    // ★ 为什么颜色不再是"裸常量"而是 pick(i) 查表：
    //   Java 把 `static final int` 的**编译期常量内联到每个调用点** —— 一旦内联，
    //   运行时改 Design.XXX 对已编译的调用点毫无作用（改了个寂寞）。所以做夜间
    //   主题必须让颜色变成**方法调用**（pick），由 onDark 在运行时决定取哪套。
    //
    //   两套值**按同一索引**排列（palette[0]=亮色 / palette[1]=暗色），索引顺序
    //   由设计常量声明的先后决定；新增颜色时两行都要加，否则会错位。
    //
    //   暗色遵循 md3/design-system-summary：
    //     · §5 Elevation 用 **tone**（底 → 卡片 → 字段逐级提亮），不靠阴影；
    //     · §2 不用纯黑底、不用纯白字（foreground 用暖白 F2EDE6）；
    //     · 对比度已实算：正文 13.0:1、次要 7.0:1、各语义色 5.6~10:1（在底/卡/字段上）。
    /** onDark 明暗开关，由 NightMode.apply() 在构建 UI **之前**设置。 */
    public static boolean onDark = false;

    private static final int[][] palette = new int[2][];

    static {
        // [0] 亮色
        palette[0] = new int[]{
            0xFFF3EEE0, 0xFFEFE9D9, 0xFFEAE3D1, 0xFFFFFDF8,
            0xFFFFFFFF, 0x0F000000, 0x08000000, 0xFF3F5BD8,
            0x1A3F5BD8, 0xFF3149B8, 0xFF0B7A57, 0x1A0B7A57,
            0xFF9C5A00, 0x1A9C5A00, 0xFFC92A2A, 0x1AC92A2A,
            0xFF1864AB, 0x1A1864AB, 0xFF6B6252, 0x1A6B6252,
            0xFF2B2620, 0xFF6B6252, 0xFF6B6252, 0xFFFFFFFF,
            0xFFE4DCC8, 0x14000000, 0xF7FFFDF8, 0xFFF5F1E7,
            0xFFF5F1E7, 0xFF3B5BDB, 0xFF0B7A57, 0xFFC2410C,
            0xFF5F3DC4, 0xFF0B7285, 0xFFB01B4F,
0xFF3F6212,0xFF7A5B0B,
0xFF12617A,
0xFF8E24AA,
0xFF1B7F79,
0xFFB35900,
 };
            // [1] 暗色
            //   ⚠️ 索引 22/23 是 TEXT_TERTIARY() / TEXT_ON_ACCENT() —— 注意**声明顺序**
            //   与直觉相反：TERTIARY 在 ON_ACCENT 之前（见文件上方常量声明）。
            //   曾经按直觉排反过一次，导致暗色 TERTIARY 拿到暗底色（文字隐形），
            //   由 verify_palette.py 的 tone 阶梯断言抓出。改这里后务必重跑那个脚本。
            palette[1] = new int[]{
                0xFF1A1714, 0xFF201C19, 0xFF262220, 0xFF2A2623,
                0xFF322E2B, 0x1AFFFFFF, 0x0FFFFFFF, 0xFF8FA5FF,
                0x1A8FA5FF, 0xFFA5B6FF, 0xFF5FD3A6, 0x1A5FD3A6,
                0xFFF0B357, 0x1AF0B357, 0xFFFF8A8A, 0x1AFF8A8A,
                0xFF6FB8F0, 0x1A6FB8F0, 0xFFB8AFA2, 0x1AB8AFA2,
                0xFFF2EDE6, 0xFFB8AFA2, 0xFFB8AFA2, 0xFF1A1714,
                0xFF3A3532, 0x1AFFFFFF, 0xF71C1917, 0xFF221E1C,
                0xFF34302D, 0xFF8FA5FF, 0xFF5FD3A6, 0xFFFFA06B,
                0xFFB79CFF, 0xFF6FD3E0, 0xFFFF9EB8,
0xFFA8CC5A,0xFFE0BE62,
0xFF7FD4E8,
0xFFCE93D8,
0xFF6FD9D0,
0xFFE8A857,
 };
        }

    /** pick 按当前明暗取色（**不要**再把这些值当编译期常量用）。 */
    // ★★ 2.86 修复：颜色必须是**方法**（XXX()），不能是 static final 字段。
    //
    //   曾写成 `public static final int GLASS_FILL() = pick(3);` —— 那只是
    //   **类初始化时求值一次**的常量，之后调用点被编译成 `getstatic`，
    //   运行时改 onDark 完全无效（javap 实测确认）。
    //   症状：夜间模式开关点了没反应，或只在重启后才生效。
    //
    //   改回字段的后果 = 夜间模式再次失效。改这里之前先想清楚。
    private static int pick(int i) {
        int[] p = palette[onDark ? 1 : 0];
        return (i >= 0 && i < p.length) ? p[i] : p[0];
    }

    // ── 颜色 ────────────────────────────────────────────────────────────────
    // 背景渐变三档（TL_BR：左上 → 右下）。★ 用户指定**米黄**暖底：
    // 不用近白（刺眼/在暖色温屏上发飘），用低饱和的暖米黄——比纯白柔和、耐看，
    // 又不至于黄到发脏。三档靠明度差做渐变（避免纯平色块显得死板）。
    public static int BG_DEEP() { return pick(0); }  // 0xFFF3EEE0
    public static int BG_MID() { return pick(1); }  // 0xFFEFE9D9
    public static int BG_RISE() { return pick(2); }  // 0xFFEAE3D1

    // 卡片：**纯白** —— 米黄底上白卡对比干净、有浮起感（亮色卡片式的核心手法）。
    // 描边压到极淡，主要靠 Ui.card 的阴影分层。
    public static int GLASS_FILL() { return pick(3); }  // 0xFFFFFDF8 // 近纯白（带一丝暖，协调米黄底）
    public static int GLASS_FILL_STRONG() { return pick(4); }  // 0xFFFFFFFF // 纯白（弹层底）
    public static int GLASS_STROKE() { return pick(5); }  // 0x0F000000 // 6% 黑极淡描边
    public static int GLASS_STROKE_SOFT() { return pick(6); }  // 0x08000000

    // 强调色：靛蓝（白底/米黄底上对比度都够）。米黄暖底上略偏深的靛蓝更稳。
    public static int ACCENT() { return pick(7); }  // 0xFF3F5BD8
    public static int ACCENT_SOFT() { return pick(8); }  // 0x1A3F5BD8
    public static int ACCENT_DEEP() { return pick(9); }  // 0xFF3149B8

    // ★ 2.72 对比度审计（按 design-taste：craft-floor「Contrast」/ colour §8）：
    //   实测这四档状态色**作正文色**时不足 4.5:1（白卡上），已整体调深——
    //     OK() 0CA678 3.06 → 0B7A57 5.25 ｜ WARN() E8930C 2.40 → 9C5A00 5.33
    //     DANGER() E03131 4.44 → C92A2A 5.37 ｜ INFO() 1C7ED6 4.13 → 1864AB 5.99
    //   色相不变（仍是绿/琥珀/红/蓝），只是"变深到能当字色"；同时白字压在其上
    //   也都 ≥5:1（填充按钮用）。改这里之前先跑一遍对比度，别凭眼色改浅。
    public static int OK() { return pick(10); }  // 0xFF0B7A57
    public static int OK_SOFT() { return pick(11); }  // 0x1A0B7A57
    public static int WARN() { return pick(12); }  // 0xFF9C5A00
    public static int WARN_SOFT() { return pick(13); }  // 0x1A9C5A00
    public static int DANGER() { return pick(14); }  // 0xFFC92A2A
    public static int DANGER_SOFT() { return pick(15); }  // 0x1AC92A2A
    public static int INFO() { return pick(16); }  // 0xFF1864AB
    public static int INFO_SOFT() { return pick(17); }  // 0x1A1864AB
    public static int MUTED() { return pick(18); }  // 0xFF6B6252
    public static int MUTED_SOFT() { return pick(19); }  // 0x1A6B6252

    // 文字层级（米黄暖底上：暖调深褐灰 → 中灰，比纯黑温和）。
    // ★ 2.72：原来有第三档 TEXT_TERTIARY(9A8F7C)，作 11sp 小字时仅 2.75:1（远低于 4.5）。
    //   craft-floor 明确"不要在角色之间再造灰阶：要更安静的字就用 --muted"，
    //   实测在暖灰家族里找一档"更浅但仍合格"的颜色只会落回 TEXT_SECONDARY() 本身
    //   （#896362 与 6B6252 肉眼几无差别）—— 所以直接合并，不留第四档。
    public static int TEXT_PRIMARY() { return pick(20); }  // 0xFF2B2620
    public static int TEXT_SECONDARY() { return pick(21); }  // 0xFF6B6252
    /**
     * TEXT_TERTIARY() 已并入 TEXT_SECONDARY()（2.72）。
     *
     * 保留这个常量名只为不动 38 处调用点，值 = TEXT_SECONDARY()。**新代码不要再用它**，
     * 需要次要文字就用 TEXT_SECONDARY()（全工程只有两级文字：主 / 次）。
     */
    @Deprecated
    public static int TEXT_TERTIARY() { return pick(22); }  // 0xFF6B6252
    public static int TEXT_ON_ACCENT() { return pick(23); }  // 0xFFFFFFFF // accent/danger 填充上的文字用白

    public static int TRACK() { return pick(24); }  // 0xFFE4DCC8
    public static int DIVIDER() { return pick(25); }  // 0x14000000
    public static int NAV_BG() { return pick(26); }  // 0xF7FFFDF8 // 底部导航：近不透明白（微暖）
    // CODE_BG() 代码/日志控制台的浅暖灰底（配深色等宽字，不用近黑底）。
    public static int CODE_BG() { return pick(27); }  // 0xFFF5F1E7

    /**
     * FIELD_BG() 卡片内「字段/输入框/只读值」的底色（2.75）。
     *
     * ★ 为什么新增（taste/colour §4："Do not nest a panel inside a panel"、
     *   "a surface is told apart from the ground by tone alone … 2–6 lightness
     *   points from --bg"）：
     *   此前这类字段一律用 GLASS_FILL() 当底 —— 而卡片本身就是 GLASS_FILL()，
     *   等于**白底上套白底**：文字浮着、边界读不出来（真机截图里
     *   「接入地址」的 服务地址/API Key/可选地址 三行就是这个问题）。
     *   容器不提供任何信息时，要么给它一档色差、要么干脆不要容器。
     *
     *   这里取比卡片暗一档的暖灰（与 CODE_BG() 同族，保持"纸"的质感），
     *   色差约 4 个明度点 —— 够读出边界，又不至于把卡片打散。
     */
    public static int FIELD_BG() { return pick(28); }  // 0xFFF5F1E7

    // realm 徽章配色（每个上游域一个色相；亮色下统一取"深一档"版本保证可读）
    //
    // ★ 2.72：这批色同时用作**徽章文字色**（Ui.badge 的文字 = 该色，底 = 同色 18%）。
    //   审计发现原值作字色只有 3.06~5.46（GLOBAL 3.06 / QODER 3.38 / CODEARTS 3.52 /
    //   CN 4.25 都不足 4.5）—— 域名是面板上最常读的标识，必须清楚。已整体调深，
    //   色相身份全部保留（CN 蓝 / GLOBAL 绿 / CODEARTS 橙 / TRAE 紫 / QODER 青），
    //   调深后 5.09~7.00。改浅前先复核对比度。
    public static int REALM_CN() { return pick(29); }  // 0xFF3B5BDB
    public static int REALM_GLOBAL() { return pick(30); }  // 0xFF0B7A57
    public static int REALM_CODEARTS() { return pick(31); }  // 0xFFC2410C
    // REALM_TRAE() Trae 域色。紫色系：与 cn 蓝 / global 绿 / codearts 橙都能区分。
    public static int REALM_TRAE() { return pick(32); }  // 0xFF5F3DC4
    // REALM_QODER() Qoder 域色（2.39）。青（teal）系：与 cn 靛蓝、global 绿、
    // codearts 橙、trae 紫都拉得开距离（青≠靛蓝，偏绿而非偏紫）。
    public static int REALM_QODER() { return pick(33); }  // 0xFF0B7285
    // REALM_MINIMAX() MiniMax 域色（3.40）。玫红系：与 cn 靛蓝、global 绿、
    // codearts 橙、trae 紫、qoder 青五色都拉得开（橙与玫红差一个 60° 色相带，
    // 在 8dp 色点上仍可分辨）。深色模式下用亮一档的玫红保证可读。
    public static int REALM_MINIMAX() { return pick(34); }  // 0xFFB01B4F / dark 0xFFFF9EB8
    // REALM_MONKEYCODE() MonkeyCode 国内站（monkeycode-ai.com）域色。
    //   ★ 与 REALM_MONKEYCODE_INTL() **共用色相家族（黄绿/橄榄）**，只差明度：
    //   两个是同一平台的两个区域，网格里必须能看出"是一家"，又不能看成同一个。
    //   与已有六色（靛蓝/绿/橙/紫/青/玫红）色相都不重叠，小卡上靠色条一眼能分。
    public static int REALM_MONKEYCODE() { return pick(35); }  // 0xFF3F6212 / dark 0xFFA8CC5A
    // REALM_MONKEYCODE_INTL() MonkeyCode 国际站（monkeycode-ai.net）域色：同族暗金。
    public static int REALM_MONKEYCODE_INTL() { return pick(36); }  // 0xFF7A5B0B / dark 0xFFE0BE62
    // REALM_QODER_INTL() Qoder 国际站（qoder.com / api1.qoder.sh）域色。
    //   与 REALM_QODER() 同色相家族（青），略偏蓝、明度更深：同一产品的两个站，
    //   网格里要能看出“是一家”，又不能看成同一个（模型清单与额度政策都不同）。
public static int REALM_QODER_INTL() { return pick(37); } //0xFF12617A / dark0xFF7FD4E8
 // REALM_OPENAI_COMPAT() openai-compat实例的域色（3.76）。
 //
 //为什么用紫色系：前七色（靛蓝/绿/橙/紫/青/玫红/黄绿/暗金/蓝青）已占满，
 //这是第8个独立色相。它与 trae的紫（0xFF5F3DC4，偏蓝紫）差在明度与
 //饱和：本色调更亮更粉（0xFF8E24AA），8dp色点上仍能分。
 //
 // ★所有 openai-compat实例**共用这一个颜色**：它们的数量是配置决定的，
 //每实例一色既不可能枚举、也没必要区分 ——用户看标签文字即可。
 public static int REALM_OPENAI_COMPAT() { return pick(38); } //0xFF8E24AA / dark0xFFCE93D8
 // REALM_XIAOHUANXIONG() 商汤小浣熊域色（3.77）。
 //
 // 青绿系（0xFF1B7F79）：与 qoder 的青（0xFF0B7285）差在绿度——
 // 小浣熊偏绿，qoder 偏蓝，8dp 色点上仍能分。
 public static int REALM_XIAOHUANXIONG() { return pick(39); } // 0xFF1B7F79 / dark 0xFF6FD9D0

 // REALM_LOBSTERAI() 有道龙虾域色（3.77）。
 //
 // 琥珀橙（0xFFB35900）：与 codearts 的橙（0xFFC2410C）差在明度与饱和——
 // 龙虾更暗更黄（琥珀），codearts 更亮更红。两者同属暖色，靠明度区分。
 public static int REALM_LOBSTERAI() { return pick(40); } // 0xFFB35900 / dark 0xFFE8A857

    // ── 尺寸（dp/sp，调用方经 Ui.dp()/sp() 换算）────────────────────────────
    public static final float RADIUS_CARD   = 16f;
    public static final float RADIUS_PILL   = 999f;
    public static final float RADIUS_INPUT  = 16f;
    // RADIUS_CHIP 小标签/药丸的圆角（比输入框小一档，避免"全是大圆角"糊成一片）。
    public static final float RADIUS_CHIP   = 12f;
    // ★ 2.78：间距一律走 **4dp 网格**（md3/design-system-summary §10：
    //   "Use the 4dp grid system. Prefer multiples of 4 for all spacing values."）。
    //   此前 PAD_CARD=18 不是 4 的倍数 —— 它会让卡片内边距与周围 16/12/8 的间距
    //   对不齐（视觉上表现为"卡片里的内容比卡片外的网格偏 2dp"）。
    public static final float PAD_PAGE      = 16f;
    public static final float PAD_CARD      = 16f;
    public static final float GAP           = 12f;
    public static final float GAP_SM        = 8f;
    public static final float GAP_XS        = 4f;
    public static final float GAP_LG        = 20f;
    public static final float STROKE_HAIR   = 1f;

    // ── 高度层级（elevation dp，2.66；2.69 起卡片不再使用）────────────────
    // ★ 2.69 结论：这三档保留但**卡片/标签一律不设 elevation**。
    //   系统阴影沿圆角 outline 的法线扩散 —— 直边外侧距离固定，圆角外侧是对角
    //   扩散（45° 最远），在「米黄底 + 近白卡」的低对比亮色风格里表现为
    //   "四角糊一块灰、四边没有"（用户连续两版反馈的问题，2.67 改圆角无效）。
    //   亮色扁平风格里分层靠「底色 + 描边」，不靠阴影。
    //   这两个常量仍被"浮层"类元素引用，故保留数值。
    public static final float ELEV_CARD       = 0f;
    public static final float ELEV_CARD_MAIN  = 0f;
    /** ELEV_OVERLAY 浮层（抽屉/弹层）—— 弹层有独立 window 背景，可安全保留。 */
    public static final float ELEV_OVERLAY    = 12f;

    // ── 字号梯度（sp）────────────────────────────────────────────────────────
    //
    // ★ 2.75 按平台基线校正（impeccable/typeset：native 平台应遵循平台规范）。
    //   校正前的主力字号是 FS_SMALL=13 / FS_MICRO=11，但**本机 Android 34 的
    //   styles.xml + dimens.xml 里**平台用途字号是：
    //     toast_text_size / notification_text_size / notification_title_text_size /
    //     floating_toolbar_text_size / resolver_tab_text_size = **14sp**
    //     notification_subtext_size = **12sp**
    //     notification_big_title_text_size = 16sp
    //   也就是说 11sp 只有平台最小正文的 0.86 倍、13sp 连"正文"都算不上 ——
    //   在 520dpi 屏上确实偏小（typeset 的另一条判据："相邻字号太近到无法承担
    //   不同职责"：11/12/13 三档挤在一起，等于没有层级）。
    //
    //   校正后（5 档，间距明显，最小档 = 平台最小值）：
    //     FS_MICRO 11 → 12   微标签（徽章/图注/hint）  = 平台 subtext
    //     FS_TINY  12 → 13   辅助文字（段落说明/次要值）—— 与 MICRO 拉开 1sp
    //     FS_SMALL 13 → 14   正文主力（83 处）          = 平台正文基线
    //     FS_BODY  15 → 16   强调正文 / 分区说明
    //     FS_TITLE 18（不动）卡片标题 / 分区标题（Bold）
    //     FS_HUGE  28（不动）页面主数值
    //     FS_DISPLAY 44（不动）仪表盘大数字
    //   调用点**一个都不用改**（全部按角色名引用），这就是把它们收敛成令牌的价值。
    public static final float FS_DISPLAY = 44f;
    public static final float FS_HUGE    = 28f;
    public static final float FS_TITLE   = 18f;
    public static final float FS_BODY    = 16f;
    public static final float FS_SMALL   = 14f;
    /**
     * FS_TINY 已并入 FS_SMALL（2.78）。
     *
     * ★ 对照 md3/design-system-summary §3 的 M3 字阶（本机取到的平台值）：
     *   label-medium 12 / body-medium 14 / body-large 16 / title-large 22 / headline-small 24。
     *   13 **不在 M3 任何一档上**，且它与 12/14 只差 1sp，承担不了独立职责
     *   （typeset 的判据："adjacent sizes too close to carry different jobs"）。
     *   故并入 14（body-medium），并把类型角色从 7 档收到 6 档。
     *   保留常量名只为不动调用点；**新代码用 FS_SMALL**。
     */
    @Deprecated
    public static final float FS_TINY    = FS_SMALL;
    public static final float FS_MICRO   = 12f;

    /**
     * INDICATOR_SIZE 触摸指示条/状态点的统一小圆点直径（dp，2.75）。
     *
     * typeset 的姊妹问题：小圆点散落各页各自写 dp(6f)/dp(8f)/dp(10f)，
     * 属于"没有角色刻度"。收敛成一个令牌，改一处全站一致。
     */
    public static final float DOT_SM = 8f;
    /** DOT_LG 状态灯等需要一眼可见的圆点。 */
    public static final float DOT_LG = 10f;

    // ── 语义辅助 ────────────────────────────────────────────────────────────

    /** realmColor 返回 realm 对应的徽章颜色（未知域回落中性灰）。 */
    public static int realmColor(String realm) {
        if (realm == null) return MUTED();
        switch (realm) {
            case "cn":       return REALM_CN();
            case "global":   return REALM_GLOBAL();
            case "codearts": return REALM_CODEARTS();
            case "trae":     return REALM_TRAE();
            case "qoder":    return REALM_QODER();
            case "qoder-intl": return REALM_QODER_INTL();
            case "minimax":  return REALM_MINIMAX();
            case "monkeycode":      return REALM_MONKEYCODE();
            case "monkeycode-intl": return REALM_MONKEYCODE_INTL();
            default:         return MUTED();
        }
    }

    /** realmLabel realm 的展示名（面板上给用户看的，不是内部标识）。 */
    public static String realmLabel(String realm) {
        if (realm == null) return "未知";
        switch (realm) {
            case "cn":       return "CodeBuddy";
            case "global":   return "WorkBuddy";
            case "codearts": return "CodeArts";
            case "trae":     return "Trae";
            case "qoder":    return "Qoder";
            case "qoder-intl": return "Qoder INTL";
            case "minimax":  return "MiniMax";
            case "monkeycode":      return "MonkeyCode";
            case "monkeycode-intl": return "MonkeyCode INTL";
            default:         return realm;
        }
    }

    /**
     * healthColor 按健康度取色（0..1）。
     *
     * 阈值取 0.6/0.3：只要还有六成账号可用就显示绿色——多账号池的价值就在于
     * 单号故障不影响服务，过早上黄灯会让用户误判系统有问题。
     */
    public static int healthColor(double ratio) {
        if (ratio >= 0.6) return OK();
        if (ratio >= 0.3) return WARN();
        return DANGER();
    }

    /**
     * tinted 把"次要文字"用主色**降饱和**得出的一档，而不是另一支灰色（2.72）。
     *
     * craft-floor："On coloured surfaces, tint secondary text from that hue or the
     * foreground; never gray." 用在有色底（如 chip 的浅色 blob）上时，直接叠中性灰
     * 会发脏；从该色相推一档同族暗色（保持色相、压明度）才是"同一套色"的次要层级。
     *
     * @param color 底色（通常是该元素的语义色）
     * @param ink   该色相上"主文字"应有的深色（默认 TEXT_PRIMARY()）
     */
    public static int tinted(int color, int ink) {
        // 与 ink 混合 55%：既保留色相，又把明度拉到可读区间（≥4.5:1 有保障，
        // 因为 ink 本身是 12.9:1 一档）。
        return Design.mix(color, ink, 0.55f);
    }
public static int alpha(int c, float k) {
        int a = Math.round(Color.alpha(c) * k);
        return (c & 0x00FFFFFF) | (a << 24);
    }

    /** mix 线性混色（t=0 取 a，t=1 取 b）。用于渐变的中间色。 */
    public static int mix(int a, int b, float t) {
        float k = Math.max(0f, Math.min(1f, t));
        int ar = (a >> 16) & 0xFF, ag = (a >> 8) & 0xFF, ab = a & 0xFF, aa = (a >>> 24);
        int br = (b >> 16) & 0xFF, bg = (b >> 8) & 0xFF, bb = b & 0xFF, ba = (b >>> 24);
        return ((int) (aa + (ba - aa) * k) << 24)
             | ((int) (ar + (br - ar) * k) << 16)
             | ((int) (ag + (bg - ag) * k) << 8)
             |  (int) (ab + (bb - ab) * k);
    }
}
