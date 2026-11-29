// Ui.java — 视图构建与背景绘制的通用工具。
//
// 纯 Android SDK 手搓玻璃拟态必然反复写「GradientDrawable + 圆角 + 描边」，
// 这里收成几个工厂方法，页面代码只表达意图（我要一张卡片 / 一个药丸标签），
// 不重复堆 drawable 参数。
package com.wb2hub.app.ui;

import android.content.Context;
import android.graphics.Canvas;
import android.graphics.drawable.GradientDrawable;
import android.graphics.drawable.RippleDrawable;
import android.content.res.ColorStateList;
import android.util.TypedValue;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.widget.LinearLayout;
import android.widget.TextView;

public final class Ui {
    private Ui() {}

    // ── 单位换算 ────────────────────────────────────────────────────────────
    public static int dp(Context c, float v) {
        return Math.round(TypedValue.applyDimension(
            TypedValue.COMPLEX_UNIT_DIP, v, c.getResources().getDisplayMetrics()));
    }

    public static int sp(Context c, float v) {
        return Math.round(TypedValue.applyDimension(
            TypedValue.COMPLEX_UNIT_SP, v, c.getResources().getDisplayMetrics()));
    }

    // ── 背景工厂 ────────────────────────────────────────────────────────────

    /** solid 单色圆角背景（可选描边）。 */
    public static GradientDrawable solid(int color, float radiusDp, Context c) {
        return solid(color, radiusDp, 0, 0, c);
    }

    public static GradientDrawable solid(int color, float radiusDp, int strokeColor,
                                         float strokeDp, Context c) {
        GradientDrawable d = new GradientDrawable();
        d.setShape(GradientDrawable.RECTANGLE);
        d.setColor(color);
        d.setCornerRadius(dp(c, radiusDp));
        if (strokeDp > 0 && strokeColor != 0) {
            d.setStroke(dp(c, strokeDp), strokeColor);
        }
        return d;
    }

    /** glass 玻璃卡片背景：半透明填充 + 细描边 + 大圆角。 */
    public static GradientDrawable glass(Context c, float radiusDp, boolean strong) {
        return solid(strong ? Design.GLASS_FILL_STRONG() : Design.GLASS_FILL(),
            radiusDp, Design.GLASS_STROKE(), Design.STROKE_HAIR, c);
    }

    /** glass 默认玻璃卡片（标准圆角）。 */
    public static GradientDrawable glass(Context c) {
        return glass(c, Design.RADIUS_CARD, false);
    }

    /** pill 药丸标签背景（全圆角 + 半透明状态色）。 */
    public static GradientDrawable pill(int color, Context c) {
        return solid(Design.alpha(color, 0.18f), Design.RADIUS_PILL,
            Design.alpha(color, 0.35f), Design.STROKE_HAIR, c);
    }

    /** ripple 给可点击视图加涟漪反馈（保留原背景作为 content）。 */
    public static RippleDrawable ripple(View content, GradientDrawable bg, int rippleColor) {
        return new RippleDrawable(ColorStateList.valueOf(rippleColor), bg, null);
    }

    /**
     * tappable 把一个视图变成"看起来可点、点下去有反馈"（2.66）。
     *
     * ★ 为什么加：全工程此前有 `Ui.ripple` 定义但 **0 处调用** —— 所有自绘卡片/行/
     * 药丸都是"静默可点"，手指按下去毫无反馈，这是"手感欠佳"最直接的来源。
     * 统一走这里，新代码不必每次手写 RippleDrawable。
     *
     * 做法：把 v 当前背景作为 ripple 的 content（保留原有外观），涟漪色用强调色的
     * 低透明度版本（在浅色底上与白卡协调，不会突兀）。
     */
    public static void tappable(View v) {
        tappable(v, Design.ACCENT());
    }

    /** tappable 指定涟漪色（默认强调色）。 */
    public static void tappable(View v, int rippleColor) {
        android.graphics.drawable.Drawable bg = v.getBackground();
        GradientDrawable base;
        if (bg instanceof GradientDrawable) {
            base = (GradientDrawable) bg;
        } else {
            // 没有可复用的圆角背景：给一层透明底，仅保留涟漪（不改变视觉）。
            base = new GradientDrawable();
            base.setColor(0x00000000);
        }
        v.setBackground(new RippleDrawable(
            ColorStateList.valueOf(Design.alpha(rippleColor, 0.22f)), base, null));
        // ★ 不在这里 setClickable(true)：Android 的 setOnClickListener 会自动置
        // clickable。若此处强制可点，那些"只是长得像按钮的展示元素"会变成
        // 可点但不做事、白白吃掉触摸事件（隐蔽的交互 bug）。
    }

    /**
     * tnum 把 TextView 的数字切成**等宽数字**（tabular figures，2.75）。
     *
     * ★ 为什么需要（impeccable/typeset 明确要求："Use numeric, tabular, code, and
     *   label features when their content benefits."）：
     *   本工程是数据密集面板 —— token 数、百分比、额度、速率都在**轮询刷新**
     *   （总览 3s、日志 2s）。比例字体里 "3" 比 "18" 窄，数字一变，右侧对齐的
     *   整列就跟着左右抖动；多行数字也没法一眼比大小。tabular 让每个数字等宽，
     *   列对齐稳定、扫读快。实测此前全工程 0 处使用 —— 这是纯粹漏掉的一项。
     */
    public static TextView tnum(TextView t) {
        if (t != null) t.setFontFeatureSettings("tnum");
        return t;
    }

    /** num 一行"数值"文本：等宽数字 + 指定字号/颜色（数据列专用）。 */
    public static TextView num(Context c, String s, float sizeSp, int color) {
        return tnum(text(c, s, sizeSp, color));
    }

    /** 页面根背景：竖直渐变（深 → 稍亮），模拟环境光。 */
    public static GradientDrawable pageBackground() {
        return new GradientDrawable(GradientDrawable.Orientation.TL_BR,
            new int[]{Design.BG_DEEP(), Design.BG_MID(), Design.BG_RISE()});
    }

    // ── 文本工厂 ────────────────────────────────────────────────────────────

    public static TextView text(Context c, String s, float sizeSp, int color) {
        TextView t = new TextView(c);
        t.setText(s == null ? "" : s);
        t.setTextSize(sizeSp);
        t.setTextColor(color);
        return t;
    }

    public static TextView title(Context c, String s) {
        return text(c, s, Design.FS_TITLE, Design.TEXT_PRIMARY());
    }

    /**
     * heading 卡片标题（2.66）：比 title 更重、带字重层级。
     *
     * ★ 为什么单列：全工程 `Typeface` 手工设置散落 27 处，字重完全靠"记得加"，
     * 结果同级标题在一处是粗体、另一处不是 → 视觉层级不稳（"欠美观"的一个来源）。
     * 收敛成 heading/strong 两个入口，层级由工厂保证，页面不必各自 setTypeface。
     */
    public static TextView heading(Context c, String s) {
        TextView t = text(c, s, Design.FS_TITLE, Design.TEXT_PRIMARY());
        t.setTypeface(android.graphics.Typeface.create(
            android.graphics.Typeface.DEFAULT, android.graphics.Typeface.BOLD));
        return t;
    }

    /** strong 把已有 TextView 加粗（收敛散落的 setTypeface，语义化调用点）。 */
    public static TextView strong(TextView t) {
        t.setTypeface(android.graphics.Typeface.create(
            android.graphics.Typeface.DEFAULT, android.graphics.Typeface.BOLD));
        return t;
    }

    public static TextView body(Context c, String s) {
        return text(c, s, Design.FS_BODY, Design.TEXT_PRIMARY());
    }

    public static TextView label(Context c, String s) {
        return text(c, s, Design.FS_SMALL, Design.TEXT_SECONDARY());
    }

    public static TextView micro(Context c, String s) {
        return text(c, s, Design.FS_MICRO, Design.TEXT_TERTIARY());
    }

    /** 分区标题（小号大写感 + 次要色，用于卡片组之间的引导）。 */
    public static TextView section(Context c, String s) {
        TextView t = text(c, s, Design.FS_SMALL, Design.TEXT_TERTIARY());
        t.setPadding(dp(c, 4), dp(c, Design.GAP_LG), dp(c, 4), dp(c, Design.GAP_SM));
        return t;
    }

    /** 徽章：小号药丸标签（realm 标识、任务状态等）。 */
    public static TextView badge(Context c, String s, int color) {
        TextView t = text(c, s, Design.FS_MICRO, color);
        t.setBackground(pill(color, c));
        t.setPadding(dp(c, 8), dp(c, 3), dp(c, 8), dp(c, 3));
        return t;
    }

    /** 主按钮外观（填充强调色、深色文字）。自带触摸反馈（2.66）。 */
    public static void asPrimaryButton(Context c, TextView b) {
        b.setTextColor(Design.TEXT_ON_ACCENT());
        b.setBackground(solid(Design.ACCENT(), Design.RADIUS_INPUT, c));
        b.setPadding(dp(c, 16), dp(c, 12), dp(c, 16), dp(c, 12));
        b.setGravity(Gravity.CENTER);
        // ★ 工厂内直接加涟漪（2.66）：按钮是本工程最普遍的可点元素，在工厂加一次
        // 就覆盖所有调用点 —— 比逐个调用处补 Ui.tappable() 更不容易漏。
        tappable(b, Design.TEXT_ON_ACCENT());
    }

    /** 次按钮外观（玻璃底、强调色文字）。自带触摸反馈（2.66）。 */
    public static void asGhostButton(Context c, TextView b) {
        b.setTextColor(Design.ACCENT());
        b.setBackground(solid(Design.ACCENT_SOFT(), Design.RADIUS_INPUT,
            Design.alpha(Design.ACCENT(), 0.35f), Design.STROKE_HAIR, c));
        b.setPadding(dp(c, 14), dp(c, 11), dp(c, 14), dp(c, 11));
        b.setGravity(Gravity.CENTER);
        tappable(b, Design.ACCENT());
    }

    // ── 布局工厂 ────────────────────────────────────────────────────────────

    public static LinearLayout column(Context c) {
        LinearLayout l = new LinearLayout(c);
        l.setOrientation(LinearLayout.VERTICAL);
        return l;
    }

    public static LinearLayout row(Context c) {
        LinearLayout l = new LinearLayout(c);
        l.setOrientation(LinearLayout.HORIZONTAL);
        l.setGravity(Gravity.CENTER_VERTICAL);
        return l;
    }

    /** 撑开器（把后续视图推到行尾）。 */
    public static View spacer(Context c) {
        View v = new View(c);
        v.setLayoutParams(new LinearLayout.LayoutParams(0, 1, 1f));
        return v;
    }

    public static LinearLayout.LayoutParams lp(int w, int h) {
        return new LinearLayout.LayoutParams(w, h);
    }

    public static LinearLayout.LayoutParams lpw(float weight) {
        return new LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, weight);
    }

    public static LinearLayout.LayoutParams lpw(float weight, int h) {
        return new LinearLayout.LayoutParams(0, h, weight);
    }

    /** 间距视图（垂直或水平空隙）。 */
    public static View gap(Context c, float dp) {
        View v = new View(c);
        v.setLayoutParams(new LinearLayout.LayoutParams(dp(c, dp), dp(c, dp)));
        return v;
    }

    public static void margin(View v, Context c, float l, float t, float r, float b) {
        ViewGroup.LayoutParams p = v.getLayoutParams();
        if (p instanceof ViewGroup.MarginLayoutParams) {
            ViewGroup.MarginLayoutParams mp = (ViewGroup.MarginLayoutParams) p;
            mp.setMargins(dp(c, l), dp(c, t), dp(c, r), dp(c, b));
            v.setLayoutParams(mp);
        }
    }

    /** 卡片容器：白底 + 大圆角 + 柔和投影（亮色下靠**阴影**分层，不靠描边）。 */
    public static LinearLayout card(Context c) {
        return card(c, Design.ELEV_CARD);
    }

    /**
     * card 卡片容器：白底 + 大圆角 + 极淡描边，**不再投系统阴影**（2.69）。
     *
     * ★ 为什么彻底去掉 elevation 阴影（这是"四角有阴影、四边没有"的正解）：
     *   Android 的系统阴影轮廓取自 View 的 outline（= 圆角矩形），沿轮廓**法线**
     *   向外扩散。直边外侧是水平/垂直扩散，距离固定；而圆角外侧是**对角**扩散，
     *   到卡片边界的距离随曲率变化、在 45° 处最大 —— 结果就是四角糊出一块灰、
     *   四条直边干干净净。在深色底上不明显，但在「米黄底 + 近白卡」这种低对比
     *   亮色风格里非常扎眼。2.67 曾试图用"圆角 drawable 派生 outline"消除它，
     *   实测无效：问题不在圆角是否吻合，而在系统阴影**本身就长这样**。
     *
     * 正解：亮色风格里分层靠「底色 + 描边」而不是阴影 —— 白卡浮在米黄底上，
     * 明度对比已经足够，再叠一层灰只会显脏。故此处不设 elevation，
     * height 参数保留仅为兼容既有调用点（签名不变，避免大面积改调用）。
     */
    public static LinearLayout card(Context c, float ignoredElevationDp) {
        LinearLayout l = column(c);
        // 背景 = 圆角 GradientDrawable（glass）。不设 elevation（见上方说明）。
        l.setBackground(glass(c));
        l.setPadding(dp(c, Design.PAD_CARD), dp(c, Design.PAD_CARD),
            dp(c, Design.PAD_CARD), dp(c, Design.PAD_CARD));
        return l;
    }

    /**
     * flat 无内边距的卡片容器（2.69）。
     *
     * 用途：**分段列表**（设置页把「关于」里的多张卡合成一张、每段自带分割线）。
     * 与 card 的区别只有一点：不设 PAD_CARD 内边距 —— 让每段自己控制左右留白，
     * 使分割线能通栏、段与段贴紧，整体看起来是"一张卡里的若干行"而非"一摞卡"。
     */
    public static LinearLayout flat(Context c) {
        LinearLayout l = column(c);
        l.setBackground(glass(c));
        return l;
    }

    /** divider 分段之间的极细分割线（通栏，靠调用方给左右内边距）。 */
    public static View divider(Context c) {
        View v = new View(c);
        v.setBackgroundColor(Design.DIVIDER());
        v.setLayoutParams(new LinearLayout.LayoutParams(
            ViewGroup.LayoutParams.MATCH_PARENT, Math.max(1, dp(c, 0.7f))));
        return v;
    }

    /**
     * FlowLayout 简易流式布局：子项从左到右排列，放不下就换行。
     *
     * ★ 为什么不能用横向 LinearLayout 一排塞完（这是"模型芯片行有大片空白"的根因）：
     * LinearLayout 测量第 N 个子项时只给它「父宽 − 已用宽」的 AT_MOST 约束，
     * 放不下的末尾子项**不会换到下一行**，而是被压窄 → 文本在胶囊**内部**折成
     * 两行 → 整行高度翻倍，于是各域行高参差不齐、行与行之间出现大块空白。
     * 这里改成真正的换行：每个子项按自身固有宽度测量，排满一行就另起一行，
     * 行高由该行最高子项决定 —— 药丸永远单行、行距均匀紧凑。
     *
     * 纯手写（不引 FlexboxLayout）：本工程零第三方依赖，见类头注释。
     */
    public static class FlowLayout extends ViewGroup {
        private final int hGap;
        private final int vGap;

        public FlowLayout(Context c) {
            this(c, dp(c, 6f), dp(c, 6f));
        }

        public FlowLayout(Context c, int hGapPx, int vGapPx) {
            super(c);
            this.hGap = hGapPx;
            this.vGap = vGapPx;
        }

        /** 以「最多可用宽度」为上限测量子项，让它按固有宽度自然收缩（不强制占满）。 */
        private static int atMost(int size) {
            return MeasureSpec.makeMeasureSpec(Math.max(0, size), MeasureSpec.AT_MOST);
        }

        @Override
        protected void onMeasure(int widthSpec, int heightSpec) {
            int width = MeasureSpec.getSize(widthSpec);
            int avail = width - getPaddingLeft() - getPaddingRight();
            if (avail <= 0) avail = Integer.MAX_VALUE >> 2;

            int x = 0, rowH = 0, totalH = 0, maxW = 0;
            // ★ 高度上限（2.49 修 P1）：FlowLayout 常挂在 ScrollView 内，此时
            //   heightSpec 是 UNSPECIFIED，getSize() = 0 → atMost(0) 会把每个子项
            //   高度约束成 0，整行塌成 0 高（药丸看不见）。UNSPECIFIED 时改用
            //   一个足够大的上限，让子项按自身高度测量。
            int availH = MeasureSpec.getSize(heightSpec);
            if (MeasureSpec.getMode(heightSpec) == MeasureSpec.UNSPECIFIED || availH <= 0) {
                availH = Integer.MAX_VALUE >> 2;
            }
            for (int i = 0; i < getChildCount(); i++) {
                View ch = getChildAt(i);
                if (ch.getVisibility() == GONE) continue;
                // ★ 关键：以 **avail（整行可用宽）** 而非"剩余宽"为上限测量 ——
                //   保证子项拿到的是自己的固有宽度，而不是被前面项挤扁后的宽度
                //   （否则药丸内部又会折行，回到原来那个 bug）。
                ch.measure(atMost(avail), atMost(availH));
                int cw = ch.getMeasuredWidth();
                int chh = ch.getMeasuredHeight();
                if (x > 0 && x + cw > avail) {   // 放不下 → 换行
                    totalH += rowH + vGap;
                    x = 0;
                    rowH = 0;
                }
                x += cw + hGap;
                if (chh > rowH) rowH = chh;
                int rowRight = x - hGap;
                if (rowRight > maxW) maxW = rowRight;
            }
            totalH += rowH;
            int w = getPaddingLeft() + maxW + getPaddingRight();
            int h = getPaddingTop() + totalH + getPaddingBottom();
            setMeasuredDimension(resolveSize(w, widthSpec), resolveSize(h, heightSpec));
        }

        @Override
        protected void onLayout(boolean changed, int l, int t, int r, int b) {
            int availW = r - l - getPaddingLeft() - getPaddingRight();
            if (availW <= 0) availW = Integer.MAX_VALUE >> 2;
            int x = getPaddingLeft();
            int y = getPaddingTop();
            int rowH = 0;
            for (int i = 0; i < getChildCount(); i++) {
                View ch = getChildAt(i);
                if (ch.getVisibility() == GONE) continue;
                int cw = ch.getMeasuredWidth();
                int chh = ch.getMeasuredHeight();
                if (i > 0 && x + cw > getPaddingLeft() + availW) {
                    x = getPaddingLeft();
                    y += rowH + vGap;
                    rowH = 0;
                }
                ch.layout(x, y, x + cw, y + chh);
                x += cw + hGap;
                if (chh > rowH) rowH = chh;
            }
        }
    }
}
