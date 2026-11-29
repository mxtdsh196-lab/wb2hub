// BottomNav.java — 5 项底部导航（自绘 ViewGroup）。
//
// 为什么不用系统 TabLayout/BottomNavigationView：那些来自 material/components AAR，
// 本工程走 javac + d8 直编链无法解析 AAR，且它们的默认视觉（白底、直角高亮）
// 与深色玻璃拟态不兼容，改造量大于自绘。
//
// 视觉：
//   - 半透明深底 + 顶部一根极细分隔线，浮在内容之上（不是把内容顶开）
//   - 选中项：图标 + 文字同为强调色，且图标背后有一枚低透明度药丸底
//   - 未选中项：中性灰，无底
// 图标全部是代码画的几何形状（圆/方/线），不引矢量化资源，避免 dp 换算失误。
package com.wb2hub.app.ui;

import android.content.Context;
import android.graphics.Canvas;
import android.graphics.Paint;
import android.graphics.Path;
import android.graphics.RectF;
import android.graphics.Typeface;
import android.view.MotionEvent;
import android.view.View;
import android.view.ViewGroup;

public class BottomNav extends ViewGroup {

    /** 导航项：标签 + 图标类型。 */
    public static final int ICON_DASHBOARD = 0;
    public static final int ICON_ACCOUNTS  = 1;
    public static final int ICON_TASKS     = 2;
    public static final int ICON_DEBUG     = 3;
    public static final int ICON_SETTINGS  = 4;
    /** ICON_MODELS 模型广场（2.52 新增第 6 页）：网格方块图标。 */
    public static final int ICON_MODELS    = 5;
    /** ICON_USAGE 用量统计（2.55）：柱状/序列图标。 */
    public static final int ICON_USAGE     = 6;
    /** ICON_MORE 「更多」（2.57）：三点菜单，点开侧边抽屉。 */
    public static final int ICON_MORE      = 7;
    /**
     * 底部导航项（2.77 修正：仍是 4 项）。
     *
     * ★ 我此前把「介绍/设置」加到了**底栏**，理解错了用户的意思 —— 用户要的是
     *   "加到侧边栏的底部"（照其参考图：抽屉/侧边栏底部有一行操作）。
     *   底栏保持 4 项不变，介绍/设置移到 ☰ 抽屉的**底部**（见 MainActivity.showMoreDrawer）。
     */
    private static final String[] DEFAULT_LABELS = {"总览", "账号", "模型", "用量"};
    private static final int[] DEFAULT_ICONS = {
        ICON_DASHBOARD, ICON_ACCOUNTS, ICON_MODELS, ICON_USAGE,
    };

    /** 点击回调（参数为索引）。 */
    public interface OnSelect {
        void onSelect(int index);
    }

    private String[] labels = DEFAULT_LABELS;
    private int[] icons = DEFAULT_ICONS;
    private int selected = 0;
    private OnSelect listener;
    private int downIndex = -1;

    private final Paint bgPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint dividerPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint iconPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint labelPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint pillPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final RectF rf = new RectF();
    private final Path path = new Path();

    private final float navHeightDp = 62f;

    public BottomNav(Context c) {
        super(c);
        setWillNotDraw(false);
        bgPaint.setColor(Design.NAV_BG());
        dividerPaint.setColor(Design.DIVIDER());
        dividerPaint.setStrokeWidth(Ui.dp(c, 1f));
        iconPaint.setStyle(Paint.Style.STROKE);
        iconPaint.setStrokeWidth(Ui.dp(c, 1.9f));
        iconPaint.setStrokeCap(Paint.Cap.ROUND);
        iconPaint.setStrokeJoin(Paint.Join.ROUND);
        labelPaint.setTextAlign(Paint.Align.CENTER);
        labelPaint.setTextSize(Ui.sp(c, Design.FS_MICRO));
        labelPaint.setTypeface(Typeface.create(Typeface.DEFAULT, Typeface.NORMAL));
        setBackgroundColor(Design.NAV_BG());
    }

    public void setOnSelect(OnSelect l) { this.listener = l; }

    public int getSelected() { return selected; }

    /** setSelected 更新选中态（不触发回调，供页面主动同步）；-1 表示不高亮任何项。 */
    public void setSelected(int index) {
        if (index < -1 || index >= labels.length || index == selected) return;
        selected = index;
        invalidate();
    }

    @Override
    protected void onMeasure(int widthMeasureSpec, int heightMeasureSpec) {
        int w = MeasureSpec.getSize(widthMeasureSpec);
        int h = Ui.dp(getContext(), navHeightDp);
        // 加上系统导航栏内边距（手势条区域），否则最后一行文字会被挡住。
        setMeasuredDimension(w, h + navBarInset());
    }

    /** navBarInset 读取窗口底部系统栏高度（无则 0）。 */
    private int navBarInset() {
        android.view.WindowInsets ins = getRootWindowInsets();
        if (ins == null) return Ui.dp(getContext(), 8);
        if (android.os.Build.VERSION.SDK_INT >= 30) {
            return ins.getInsets(android.view.WindowInsets.Type.navigationBars()).bottom;
        }
        return Ui.dp(getContext(), 8);
    }

    @Override
    protected void onLayout(boolean changed, int l, int t, int r, int b) {
        // 自绘容器：不给子视图布局（无子视图）。
    }

    @Override
    protected void onDraw(Canvas canvas) {
        float w = getWidth(), h = getHeight();
        int inset = navBarInset();
        float rowH = h - inset;

        canvas.drawRect(0, 0, w, h, bgPaint);
        canvas.drawLine(0, 0, w, 0, dividerPaint);

        int n = labels.length;
        float cellW = w / n;
        float iconCY = rowH * 0.36f;

        for (int i = 0; i < n; i++) {
            float cx = cellW * i + cellW / 2f;
            boolean on = i == selected;
            int color = on ? Design.ACCENT() : Design.TEXT_TERTIARY();
            iconPaint.setColor(color);
            labelPaint.setColor(color);

            if (on) {
                // 选中药丸底：低透明度强调色，尺寸略大于图标本身。
                float pw = Ui.dp(getContext(), 42f), ph = Ui.dp(getContext(), 26f);
                rf.set(cx - pw / 2f, iconCY - ph / 2f, cx + pw / 2f, iconCY + ph / 2f);
                pillPaint.setColor(Design.ACCENT_SOFT());
                float pr = ph / 2f;
                canvas.drawRoundRect(rf, pr, pr, pillPaint);
            }

            drawIcon(canvas, icons[i], cx, iconCY, Ui.dp(getContext(), 9f));
            canvas.drawText(labels[i], cx, rowH - Ui.dp(getContext(), 9f), labelPaint);
        }
    }

    /** drawIcon 画一个 18dp 见方的线稿图标（s = 半边长）。 */
    private void drawIcon(Canvas canvas, int kind, float cx, float cy, float s) {
        path.reset();
        float sw = iconPaint.getStrokeWidth();
        float r = s * 0.62f;
        switch (kind) {
            case ICON_DASHBOARD:
                // 仪表：外环 + 指针
                rf.set(cx - s, cy - s, cx + s, cy + s);
                canvas.drawArc(rf, 150f, 240f, false, iconPaint);
                canvas.drawLine(cx, cy, cx + r * 0.72f, cy - r * 0.5f, iconPaint);
                break;
            case ICON_ACCOUNTS:
                // 两个人形：头 + 肩
                canvas.drawCircle(cx - s * 0.45f, cy - s * 0.45f, s * 0.36f, iconPaint);
                rf.set(cx - s * 1.0f, cy + s * 0.05f, cx + s * 0.1f, cy + s * 0.95f);
                canvas.drawArc(rf, 180f, 180f, false, iconPaint);
                canvas.drawCircle(cx + s * 0.55f, cy - s * 0.30f, s * 0.26f, iconPaint);
                rf.set(cx + s * 0.12f, cy + s * 0.25f, cx + s * 1.0f, cy + s * 0.95f);
                canvas.drawArc(rf, 180f, 180f, false, iconPaint);
                break;
            case ICON_TASKS:
                // 清单：三行 + 勾
                for (int k = 0; k < 3; k++) {
                    float y = cy - s * 0.6f + k * s * 0.6f;
                    canvas.drawLine(cx - s * 0.25f, y, cx + s, y, iconPaint);
                    path.moveTo(cx - s, y - s * 0.26f);
                    path.lineTo(cx - s * 0.72f, y);
                    path.lineTo(cx - s, y + s * 0.26f);
                    canvas.drawPath(path, iconPaint);
                }
                break;
            case ICON_DEBUG:
                // 终端：尖括号 + 光标
                path.moveTo(cx - s * 0.7f, cy - s * 0.5f);
                path.lineTo(cx - s * 0.1f, cy);
                path.lineTo(cx - s * 0.7f, cy + s * 0.5f);
                canvas.drawPath(path, iconPaint);
                canvas.drawLine(cx + s * 0.15f, cy + s * 0.55f, cx + s * 0.95f, cy + s * 0.55f, iconPaint);
                break;
            case ICON_MODELS:
                // 模型广场：2×2 网格（每个方格一个小方块），一眼识别"模型集合"。
                for (int k = 0; k < 4; k++) {
                    float ox = (k % 2 == 0) ? -1 : 0;
                    float oy = (k < 2) ? -1 : 0;
                    float x0 = cx + ox * s * 0.92f + s * 0.06f;
                    float y0 = cy + oy * s * 0.92f + s * 0.06f;
                    rf.set(x0, y0, x0 + s * 0.82f, y0 + s * 0.82f);
                    canvas.drawRoundRect(rf, s * 0.18f, s * 0.18f, iconPaint);
                }
                break;
            case ICON_USAGE:
                // 用量：三根高低不一的竖柱（柱状图意象）。
                float bw = s * 0.42f;
                float[] hs = {s * 1.0f, s * 1.6f, s * 0.7f};
                for (int k = 0; k < 3; k++) {
                    float x0 = cx - s + k * (bw + s * 0.28f);
                    rf.set(x0, cy + s - hs[k], x0 + bw, cy + s);
                    canvas.drawRoundRect(rf, bw * 0.25f, bw * 0.25f, iconPaint);
                }
                break;
            case ICON_MORE:
                // 更多：三个横排圆点（菜单意象）。
                canvas.drawCircle(cx - s * 0.75f, cy, s * 0.24f, iconPaint);
                canvas.drawCircle(cx, cy, s * 0.24f, iconPaint);
                canvas.drawCircle(cx + s * 0.75f, cy, s * 0.24f, iconPaint);
                break;
            case ICON_SETTINGS:
            default:
                // 齿轮：中心环 + 四向齿
                canvas.drawCircle(cx, cy, s * 0.46f, iconPaint);
                for (int k = 0; k < 4; k++) {
                    double ang = Math.toRadians(45 + k * 90);
                    float x1 = cx + (float) Math.cos(ang) * s * 0.55f;
                    float y1 = cy + (float) Math.sin(ang) * s * 0.55f;
                    float x2 = cx + (float) Math.cos(ang) * s * 0.98f;
                    float y2 = cy + (float) Math.sin(ang) * s * 0.98f;
                    canvas.drawLine(x1, y1, x2, y2, iconPaint);
                }
                break;
        }
    }

    @Override
    public boolean onTouchEvent(MotionEvent e) {
        float cellW = getWidth() / (float) labels.length;
        switch (e.getActionMasked()) {
            case MotionEvent.ACTION_DOWN:
                downIndex = indexAt(e.getX(), cellW);
                // 按下即给视觉反馈（不等待抬起），符合 M3 的即时反馈原则。
                return downIndex >= 0;
            case MotionEvent.ACTION_MOVE:
                return true;
            case MotionEvent.ACTION_UP: {
                int up = indexAt(e.getX(), cellW);
                // 仅在「按下与抬起在同一格」时触发，避免滑动误点。
                if (up >= 0 && up == downIndex) {
                    if (up != selected) {
                        selected = up;
                        invalidate();
                        if (listener != null) listener.onSelect(up);
                    } else if (listener != null) {
                        // 重复点当前页：仍回调，交由页面决定「回到顶部/刷新」。
                        listener.onSelect(up);
                    }
                }
                downIndex = -1;
                return true;
            }
            case MotionEvent.ACTION_CANCEL:
                downIndex = -1;
                return true;
            default:
                return super.onTouchEvent(e);
        }
    }

    private int indexAt(float x, float cellW) {
        int i = (int) (x / cellW);
        return (i >= 0 && i < labels.length) ? i : -1;
    }

    @Override
    public boolean performClick() {
        // 无障碍：自绘容器覆写 onTouchEvent 后需转发点击语义。
        return super.performClick();
    }
}
