// IconButton.java — 自绘图标按钮（2.72）。
//
// ★ 为什么要它（design-taste: taste/tells §1 + craft-floor「Refuse」）：
//   「Emoji as icons or bullets = banned」
//   「Unicode glyphs or emoji standing in for an icon system … Icons are drawn,
//     from a real library or authored SVG, in one consistent stroke and weight.」
//
//   此前面板用 `📅`（emoji）当图标、拿 `‹ › ☰` 这些**排版字符**当箭头与菜单：
//   它们在不同 ROM/字体上是不同字形（emoji 还是彩色的、随系统版本变脸），
//   既不成套，也无法统一笔画宽度 —— 属于典型的"用字形冒充图标系统"。
//
//   这里沿工程既定路线（同 BottomNav：纯代码画几何形状，不引矢量资源，
//   避免 dp 换算与 AAR 依赖）补一个真正的图标按钮。
//
// ★ 为什么是**顶层类**而不是 Ui 的静态内部类：
//   本工程所有自绘 View（StatChipView / HeatmapView / BottomNav / EnvCardView /
//   DateRangeCalendarView / HourHeatmapView）都是顶层类，统一走同一条编译路径。
//   之前试过放在 Ui 里当内部类，d8 8.2.2 在处理该内部类的 InnerClasses 属性时
//   抛 NPE（"Cannot invoke String.length() because <parameter1> is null"）导致
//   整个 DEX 转换失败。顶层类在工程里已被反复验证可编过，故不再用内部类形式。
//
// 尺寸约定：视觉标记 sizeDp（默认 22dp），但**布局尺寸给满 44dp**
//   （最小触控目标；craft-floor「States」："Keep touch targets usable even when
//   their visible marks are small."）。
package com.wb2hub.app.ui;

import android.content.Context;
import android.graphics.Canvas;
import android.graphics.Paint;
import android.graphics.Path;
import android.graphics.RectF;
import android.view.View;

public class IconButton extends View {

public static final int ICON_CALENDAR      = 0;   // 外框 + 顶栏 + 挂耳 + 日期点
        public static final int ICON_MENU          = 1;   // 三横线
        public static final int ICON_CHEVRON_LEFT  = 2;
        public static final int ICON_CHEVRON_RIGHT = 3;
        /** ICON_INFO 介绍：圆圈 + 小写 i（2.78，抽屉底部横排用）。 */
        public static final int ICON_INFO          = 4;
        /** ICON_GEAR 设置：齿轮。 */
        public static final int ICON_GEAR          = 5;
        /** ICON_MOON 夜间：月牙。 */
        public static final int ICON_MOON          = 6;
        /** ICON_SUN 日间：圆 + 光芒。 */
        public static final int ICON_SUN           = 7;

    private final int kind;
    private final float sizeDp;
    private int tint;

    private final Paint p = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final RectF rf = new RectF();
    private final Path path = new Path();

    public IconButton(Context c, int kind, int tint) {
        this(c, kind, tint, 22f);
    }

    public IconButton(Context c, int kind, int tint, float sizeDp) {
        super(c);
        this.kind = kind;
        this.tint = tint;
        this.sizeDp = sizeDp;
        setWillNotDraw(false);
        p.setStyle(Paint.Style.STROKE);
        p.setStrokeCap(Paint.Cap.ROUND);
        p.setStrokeJoin(Paint.Join.ROUND);
        p.setColor(tint);
    }

    /** setTint 换色（状态变化时用，如未选中 → 选中）。 */
    public void setTint(int color) {
        this.tint = color;
        invalidate();
    }

    @Override
    protected void onMeasure(int widthSpec, int heightSpec) {
        // ★ 2.78：**48dp**（不是 44dp）—— md3/design-system-summary §10：
        //   "Minimum touch-target size: 48×48dp"。44 是 iOS 的 HIG 值，Android 是 48。
        int touch = Ui.dp(getContext(), 48f);
        setMeasuredDimension(resolveSize(touch, widthSpec), resolveSize(touch, heightSpec));
    }

    @Override
    protected void onDraw(Canvas canvas) {
        Context c = getContext();
        float w = getWidth(), h = getHeight();
        float s = Ui.dp(c, sizeDp) / 2f;
        float cx = w / 2f, cy = h / 2f;

        p.setStrokeWidth(Ui.dp(c, 1.8f));
        p.setColor(tint);
        // 按下时**提高**不透明度（交互态只增不减对比度）。
        p.setAlpha(isPressed() ? 255 : 215);
        p.setStyle(Paint.Style.STROKE);

        switch (kind) {
            case ICON_CALENDAR: {
                rf.set(cx - s, cy - s * 0.78f, cx + s, cy + s * 0.92f);
                float r = Ui.dp(c, 3f);
                canvas.drawRoundRect(rf, r, r, p);
                float topY = cy - s * 0.30f;
                canvas.drawLine(cx - s, topY, cx + s, topY, p);
                float earTop = cy - s * 1.05f;
                canvas.drawLine(cx - s * 0.45f, earTop, cx - s * 0.45f, cy - s * 0.70f, p);
                canvas.drawLine(cx + s * 0.45f, earTop, cx + s * 0.45f, cy - s * 0.70f, p);
                p.setStyle(Paint.Style.FILL);
                float dot = Ui.dp(c, 1.7f);
                for (int i = 0; i < 2; i++) {
                    for (int k = 0; k < 2; k++) {
                        canvas.drawCircle(cx + (i == 0 ? -s * 0.42f : s * 0.42f),
                            cy + (k == 0 ? s * 0.14f : s * 0.58f), dot, p);
                    }
                }
                break;
            }
            case ICON_MENU: {
                float lineW = s * 1.15f;
                for (int i = -1; i <= 1; i++) {
                    float y = cy + i * s * 0.52f;
                    canvas.drawLine(cx - lineW / 2f, y, cx + lineW / 2f, y, p);
                }
                break;
            }
            case ICON_CHEVRON_LEFT:
            case ICON_CHEVRON_RIGHT: {
                float dir = kind == ICON_CHEVRON_LEFT ? -1f : 1f;
                path.reset();
                path.moveTo(cx + dir * s * 0.35f, cy - s * 0.60f);
                path.lineTo(cx - dir * s * 0.35f, cy);
                path.lineTo(cx + dir * s * 0.35f, cy + s * 0.60f);
                canvas.drawPath(path, p);
                break;
            }
            case ICON_INFO: {
                // 介绍：圆圈 + 小写 i（点 + 竖笔）。
                canvas.drawCircle(cx, cy, s * 0.92f, p);
                p.setStyle(Paint.Style.FILL);
                canvas.drawCircle(cx, cy - s * 0.42f, Ui.dp(c, 1.6f), p);
                p.setStyle(Paint.Style.STROKE);
                canvas.drawLine(cx, cy - s * 0.06f, cx, cy + s * 0.48f, p);
                break;
            }
            case ICON_GEAR: {
                // 设置：中心环 + 四向齿（与 BottomNav 的齿轮同形，保持成套）。
                canvas.drawCircle(cx, cy, s * 0.44f, p);
                for (int k = 0; k < 4; k++) {
                    double ang = Math.toRadians(45 + k * 90);
                    float x1 = cx + (float) Math.cos(ang) * s * 0.56f;
                    float y1 = cy + (float) Math.sin(ang) * s * 0.56f;
                    float x2 = cx + (float) Math.cos(ang) * s * 0.95f;
                    float y2 = cy + (float) Math.sin(ang) * s * 0.95f;
                    canvas.drawLine(x1, y1, x2, y2, p);
                }
                break;
            }
            case ICON_MOON: {
                // 夜间：月牙。用"两个圆错位 + 差集"近似，纯 Path 实现不引 BlendMode。
                path.reset();
                path.addCircle(cx, cy, s * 0.85f, Path.Direction.CW);
                Path cut = new Path();
                cut.addCircle(cx + s * 0.42f, cy - s * 0.30f, s * 0.78f, Path.Direction.CCW);
                path.op(cut, Path.Op.DIFFERENCE);
                p.setStyle(Paint.Style.FILL);
                canvas.drawPath(path, p);
                p.setStyle(Paint.Style.STROKE);
                break;
            }
            case ICON_SUN: {
                // 日间：圆 + 八向光芒。
                canvas.drawCircle(cx, cy, s * 0.46f, p);
                for (int k = 0; k < 8; k++) {
                    double ang = Math.toRadians(k * 45);
                    float x1 = cx + (float) Math.cos(ang) * s * 0.66f;
                    float y1 = cy + (float) Math.sin(ang) * s * 0.66f;
                    float x2 = cx + (float) Math.cos(ang) * s * 0.98f;
                    float y2 = cy + (float) Math.sin(ang) * s * 0.98f;
                    canvas.drawLine(x1, y1, x2, y2, p);
                }
                break;
            }
            default:
                break;
        }
    }
}