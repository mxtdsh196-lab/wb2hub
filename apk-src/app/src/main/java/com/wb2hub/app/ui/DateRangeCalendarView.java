// DateRangeCalendarView.java — 可点选的月历（用量页的日期筛选器，2.70）。
//
// 为什么自绘而不用 DatePicker / CalendarView：本工程走 javac+d8 直编链，解析不了
// 任何 AAR；系统 CalendarView 的视觉（白底方格、蓝色高亮圆）与本工程的暖米黄玻璃
// 风格完全不兼容，改它比自己画还费。且我们需要的是**非系统能力**：
//   · 点一天 = 看当天；
//   · 点第二个端点 = 看这段区间（系统控件只支持单日）；
//   · 每日按用量深浅着色（一眼看出哪天用得多）。
//
// 交互（用户要求："可以点击查看当日数据，或者先后点两个端点查看某个日期段"）：
//   第 1 次点 → 选中该日（start=end=该日）；
//   再点同一天 → 取消选择（回到"全部"）；
//   点另一天   → 成为区间第二端点（自动排序 start/end）；
//   已有区间时再点 → 从这一下重新开始（start=end=新点），避免"怎么越选越乱"。
//
// 对外只暴露一个回调 onRange(start, end[, cleared])，日期一律用 "yyyy-MM-dd"
// 字符串（与网关 /v1/stats 的 daily[].date 同格式，UsagePage 直接按字符串比较过滤）。
package com.wb2hub.app.ui;

import android.content.Context;
import android.graphics.Canvas;
import android.graphics.Paint;
import android.graphics.RectF;
import android.graphics.Typeface;
import android.view.MotionEvent;
import android.view.View;

import java.util.Calendar;
import java.util.HashMap;
import java.util.Map;

public class DateRangeCalendarView extends View {

    /** OnRange 选择变化回调。start/end 为 null 表示"已清除，看全部"。 */
    public interface OnRange {
        void onRange(String start, String end);
    }

    /** values 每个日期的用量（date → token 总量），用于深浅着色。 */
    private final Map<String, Float> values = new HashMap<>();

    /** month 当前显示的月份，格式 "yyyy-MM"。 */
    private String month;
    private String selStart, selEnd;
    private OnRange listener;

    private final Paint cellPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint numPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint headPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint navPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    /** p_arrow 月份切换箭头（每条空心折线自绘，不用排版字符，见 UsagePage 说明）。 */
    private final Paint p_arrow = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final RectF rf = new RectF();

    private int accent = Design.ACCENT();
    private float maxVal = 1f;

    private static final String[] DOW = {"一", "二", "三", "四", "五", "六", "日"};

    public DateRangeCalendarView(Context c) {
        super(c);
        setWillNotDraw(false);
        numPaint.setTextAlign(Paint.Align.CENTER);
        numPaint.setTextSize(Ui.sp(c, Design.FS_MICRO));
        headPaint.setColor(Design.TEXT_SECONDARY());
        headPaint.setTextSize(Ui.sp(c, Design.FS_TINY));
        headPaint.setTextAlign(Paint.Align.CENTER);
        navPaint.setColor(Design.ACCENT());
        navPaint.setTextSize(Ui.sp(c, Design.FS_TITLE));
        navPaint.setTextAlign(Paint.Align.CENTER);
        numPaint.setTypeface(Typeface.create(Typeface.DEFAULT, Typeface.NORMAL));
        // 默认显示本月。
        Calendar cal = Calendar.getInstance();
        month = String.format(java.util.Locale.US, "%04d-%02d",
            cal.get(Calendar.YEAR), cal.get(Calendar.MONTH) + 1);
    }

    /**
     * setData 灌入各日用量。
     *
     * @param vals   date("yyyy-MM-dd") → token 总量
     * @param anchor 数据里最新的一天；首次有数据时把月历停在它所在月（否则停在今天，
     *               而多数用户的历史数据未必跨到本月，停在今天会看到空月历）。
     */
    public void setData(Map<String, Float> vals, String anchor) {
        values.clear();
        if (vals != null) values.putAll(vals);
        maxVal = 1f;
        for (Float v : values.values()) if (v != null && v > maxVal) maxVal = v;
        if (anchor != null && anchor.length() >= 7 && values.containsKey(anchor)) {
            month = anchor.substring(0, 7);
        }
        invalidate();
    }

    /** setRange 外部设置当前选择（""/null 表示无选择）。 */
    public void setRange(String start, String end) {
        this.selStart = emptyToNull(start);
        this.selEnd = emptyToNull(end);
        invalidate();
    }

    public String getStart() { return selStart; }
    public String getEnd() { return selEnd; }

    public void setOnRange(OnRange l) { this.listener = l; }

    private static String emptyToNull(String s) {
        return (s == null || s.trim().isEmpty()) ? null : s.trim();
    }

    // ── 测量 ────────────────────────────────────────────────────────────────

    /** headerH 标题行高（含左右切月箭头）。 */
    private float headerH(Context c) { return Ui.dp(c, 30f); }
    private float weekH(Context c) { return Ui.dp(c, 18f); }
    private float pad(Context c) { return Ui.dp(c, 2f); }

    @Override
    protected void onMeasure(int widthSpec, int heightSpec) {
        int w = MeasureSpec.getSize(widthSpec);
        Context c = getContext();
        int cell = (w - (int) (pad(c) * 2)) / 7;
        int h = (int) (headerH(c) + weekH(c) + cell * 6 + pad(c) * 2);
        setMeasuredDimension(w, h);
    }

    // ── 绘制 ────────────────────────────────────────────────────────────────

    @Override
    protected void onDraw(Canvas canvas) {
        super.onDraw(canvas);
        Context c = getContext();
        int w = getWidth();
        if (w <= 0) return;
        float pad = pad(c), header = headerH(c), week = weekH(c);
        float cell = (w - pad * 2) / 7f;

        // 标题：‹ 2026年10月 ›（左右箭头各占 40dp 方区，便于点中）
        String title = monthTitle(month);
        float titleY = header * 0.72f;
        // ★ 2.72：月份箭头改为**自绘**（原来是 ‹ › 排版字符 —— 见 Ui.IconButton 注释：
        //   用字符冒充图标在不同 ROM 上字形不一，不成套）。这里直接画两条折线，
        //   与日历格同一套 1.8dp 圆头笔画。
        p_arrow.setStrokeWidth(Ui.dp(c, 1.8f));
        p_arrow.setStyle(Paint.Style.STROKE);
        p_arrow.setColor(Design.ACCENT());
        float ax = pad + Ui.dp(c, 18f);
        float ay = header * 0.52f;
        float as = Ui.dp(c, 5f);
        canvas.drawLine(ax + as * 0.5f, ay - as, ax - as * 0.5f, ay, p_arrow);
        canvas.drawLine(ax - as * 0.5f, ay, ax + as * 0.5f, ay + as, p_arrow);
        float bx = w - pad - Ui.dp(c, 18f);
        canvas.drawLine(bx - as * 0.5f, ay - as, bx + as * 0.5f, ay, p_arrow);
        canvas.drawLine(bx + as * 0.5f, ay, bx - as * 0.5f, ay + as, p_arrow);
        Paint tp = new Paint(Paint.ANTI_ALIAS_FLAG);
        tp.setColor(Design.TEXT_PRIMARY());
        tp.setTextSize(Ui.sp(c, Design.FS_SMALL));
        tp.setTextAlign(Paint.Align.CENTER);
        tp.setTypeface(Typeface.create(Typeface.DEFAULT, Typeface.BOLD));
        canvas.drawText(title, w / 2f, titleY, tp);

        // 星期表头
        for (int i = 0; i < 7; i++) {
            canvas.drawText(DOW[i], pad + cell * i + cell / 2f, header + week * 0.8f, headPaint);
        }

        // 日期格
        int firstDow = firstDayOfWeek(month);          // 0=周一..6=周日
        int dayCount = daysInMonth(month);
        String today = todayStr();
        numPaint.setTextSize(Ui.sp(c, Design.FS_TINY));

        for (int d = 1; d <= dayCount; d++) {
            int slot = firstDow + d - 1;
            int col = slot % 7, row = slot / 7;
            float x = pad + col * cell;
            float y = header + week + row * cell;
            String date = month + "-" + two(d);

            rf.set(x + 2, y + 2, x + cell - 2, y + cell - 2);
            float r = Ui.dp(c, 8f);

            boolean inSel = inRange(date);
            boolean isEnd = date.equals(selStart) || date.equals(selEnd);
            Float v = values.get(date);
            boolean has = v != null && v > 0;

            if (isEnd) {
                cellPaint.setColor(accent);
            } else if (inSel) {
                cellPaint.setColor(Design.alpha(accent, 0.28f));
            } else if (has) {
                cellPaint.setColor(Design.alpha(accent, 0.12f + 0.42f * Math.min(1f, v / maxVal)));
            } else {
                // ★ 2.70：无数据的天**始终**给一层极淡底，不能留全透明。
                //   留透明的话在白色卡片上只剩一个数字，看不出"这里有日期格可点"，
                //   而且一旦整月都无数据，整个日历会看起来"空白一片/像坏了"。
                cellPaint.setColor(Design.alpha(Design.MUTED(), 0.10f));
            }
            canvas.drawRoundRect(rf, r, r, cellPaint);

            // 今天：画一圈描边（不与选中态冲突）
            if (date.equals(today) && !isEnd) {
                cellPaint.setStyle(Paint.Style.STROKE);
                cellPaint.setStrokeWidth(Ui.dp(c, 1.2f));
                cellPaint.setColor(Design.alpha(accent, 0.55f));
                canvas.drawRoundRect(rf, r, r, cellPaint);
                cellPaint.setStyle(Paint.Style.FILL);
            }

            numPaint.setColor(isEnd ? Design.TEXT_ON_ACCENT()
                : (inSel ? Design.ACCENT_DEEP() : Design.TEXT_SECONDARY()));
            canvas.drawText(String.valueOf(d), x + cell / 2f, y + cell * 0.64f, numPaint);
        }
    }

    /** drawHint 底部提示文案（由宿主页负责画更合适，这里只暴露状态）。 */

    // ── 交互 ────────────────────────────────────────────────────────────────

    @Override
    public boolean onTouchEvent(MotionEvent e) {
        if (e.getActionMasked() != MotionEvent.ACTION_UP) return true;
        Context c = getContext();
        float w = getWidth();
        float pad = pad(c), header = headerH(c), week = weekH(c);
        float cell = (w - pad * 2) / 7f;
        float x = e.getX(), y = e.getY();

        // 标题行：左/右箭头切月
        if (y < header) {
            if (x < pad + Ui.dp(c, 40f)) { shiftMonth(-1); return true; }
            if (x > w - pad - Ui.dp(c, 40f)) { shiftMonth(1); return true; }
            return true;
        }
        if (y < header + week) return true;

        int col = (int) ((x - pad) / cell);
        int row = (int) ((y - header - week) / cell);
        if (col < 0 || col > 6 || row < 0 || row > 5) return true;
        int firstDow = firstDayOfWeek(month);
        int d = row * 7 + col - firstDow + 1;
        if (d < 1 || d > daysInMonth(month)) return true;
        String date = month + "-" + two(d);
        pick(date);
        return true;
    }

    /** pick 实现"单日 → 区间 → 重选"的点选状态机（见类头注释）。 */
    private void pick(String date) {
        if (selStart == null || selEnd == null) {
            selStart = date;
            selEnd = date;
        } else if (selStart.equals(selEnd)) {
            if (date.equals(selStart)) {
                selStart = null; selEnd = null;      // 再点同一天 = 取消
            } else {
                // 第二个端点：排序，保证 start<=end（字符串比较对 yyyy-MM-dd 成立）
                if (date.compareTo(selStart) < 0) { selEnd = selStart; selStart = date; }
                else selEnd = date;
            }
        } else {
            selStart = date; selEnd = date;          // 已有区间 → 从这一下重新开始
        }
        invalidate();
        if (listener != null) listener.onRange(selStart, selEnd);
    }

    private boolean inRange(String date) {
        if (selStart == null || selEnd == null) return false;
        return date.compareTo(selStart) >= 0 && date.compareTo(selEnd) <= 0;
    }

    private void shiftMonth(int delta) {
        int y, m;
        try {
            y = Integer.parseInt(month.substring(0, 4));
            m = Integer.parseInt(month.substring(5, 7));
        } catch (Throwable t) { return; }
        m += delta;
        if (m < 1) { m = 12; y--; }
        if (m > 12) { m = 1; y++; }
        month = String.format(java.util.Locale.US, "%04d-%02d", y, m);
        invalidate();
    }

    // ── 日历数学（纯 java.util.Calendar，无第三方依赖）────────────────────────

    private static String two(int v) { return v < 10 ? "0" + v : String.valueOf(v); }

    private static String monthTitle(String ym) {
        try {
            return Integer.parseInt(ym.substring(0, 4)) + "年"
                + Integer.parseInt(ym.substring(5, 7)) + "月";
        } catch (Throwable t) { return ym; }
    }

    private static int daysInMonth(String ym) {
        try {
            int y = Integer.parseInt(ym.substring(0, 4));
            int m = Integer.parseInt(ym.substring(5, 7));
            Calendar cal = Calendar.getInstance();
            cal.set(y, m - 1, 1);
            return cal.getActualMaximum(Calendar.DAY_OF_MONTH);
        } catch (Throwable t) { return 30; }
    }

    /** firstDayOfWeek 该月 1 号是周几（0=周一..6=周日，与 DOW 表对齐）。 */
    private static int firstDayOfWeek(String ym) {
        try {
            int y = Integer.parseInt(ym.substring(0, 4));
            int m = Integer.parseInt(ym.substring(5, 7));
            Calendar cal = Calendar.getInstance();
            cal.set(y, m - 1, 1);
            int d = cal.get(Calendar.DAY_OF_WEEK);   // SUNDAY=1..SATURDAY=7
            return (d + 5) % 7;
        } catch (Throwable t) { return 0; }
    }

    private static String todayStr() {
        Calendar cal = Calendar.getInstance();
        return String.format(java.util.Locale.US, "%04d-%02d-%02d",
            cal.get(Calendar.YEAR), cal.get(Calendar.MONTH) + 1, cal.get(Calendar.DAY_OF_MONTH));
    }
}