// HeatmapView.java — 活跃热力图（GitHub 贡献图风格），2.57 新增，2.65 加翻页/月日标签。
//
// 参照 Operit「Token 使用统计」页的"活跃"卡：7 行（周一~周日）× N 列（周）的方格，
// 每格一天，按当日 token 量深浅着色。
//
// ── 2.65 变化（用户要求"还要月份和日期""活跃可翻页"）────────────────────
//   1. **翻页**：setPage(p) 控制显示哪一段（p=0 是最新的一屏，p 增大往过去翻）。
//   2. **月份标签**：列顶标"N月"（月变化处），一眼定位时间轴。
//   3. **日期标签**：底部标当前屏的起止日期（MM-DD ~ MM-DD）+ 第 x/y 页。
//   4. **格子日期**：格宽够时在格内画"日"（1..31），让每格可读。
//
// 绘制要点：
//   - 格色分 5 档（0 / 低 / 中 / 高 / 峰），用强调色不同透明度；
//   - 0 值画极淡底（TRACK），避免"空格=无数据"的歧义；
//   - 每格是自绘方块，非子视图（几十上百格，子视图测量开销大）。
package com.wb2hub.app.ui;

import android.content.Context;
import android.graphics.Canvas;
import android.graphics.Paint;
import android.graphics.RectF;
import android.view.View;

public class HeatmapView extends View {

    /** days[i] = 第 i 天的值（按日期升序，最后一个是今天）。 */
    private float[] days = new float[0];
    private String[] dates = new String[0];
    private int accent = Design.OK();

    /** page 页码：0 = 最新一屏，1 = 往前一屏，依此类推（2.65）。 */
    private int page = 0;

    private final Paint cellPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint textPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint dayPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final RectF rf = new RectF();

    private final float cellDp = 13f;
    private final float gapDp = 3f;

    public HeatmapView(Context c) {
        super(c);
        setWillNotDraw(false);
        textPaint.setColor(Design.TEXT_TERTIARY());
        textPaint.setTextSize(Ui.sp(c, Design.FS_MICRO));
        dayPaint.setColor(Design.TEXT_TERTIARY());
        dayPaint.setTextSize(Ui.sp(c, Design.FS_MICRO));
        dayPaint.setTextAlign(Paint.Align.CENTER);
    }

    /** setData 传按日升序的值序列（最后一格=今天）+ 对应日期串（yyyy-MM-dd）。 */
    public void setData(float[] vals, String[] ds, int accent) {
        this.days = vals == null ? new float[0] : vals;
        this.dates = ds == null ? new String[0] : ds;
        this.accent = accent;
        this.page = 0; // 数据刷新回到最新一屏，避免停留在越界页
        requestLayout();
        invalidate();
    }

    /** setPage 切到第 p 页（0=最新，往大=往过去）。越界自动钳制。 */
    public void setPage(int p) {
        int max = maxPage();
        this.page = Math.max(0, Math.min(p, max));
        invalidate();
    }

    public int getPage() { return page; }

    /**
     * maxPage 最大页码（数据不足一屏时为 0）。
     *
     * 页码语义：page=0 显示 [n-perPage, n)，page=1 显示 [n-2*perPage, n-perPage)…
     * 故最多能翻到 n 减到 0 为止，即 ceil(n/perPage) - 1。
     */
    public int maxPage() {
        int cols = availCols;
        if (cols <= 0 || days.length == 0) return 0;
        int perPage = cols * 7;
        int pages = (days.length + perPage - 1) / perPage; // ceil(n/perPage)
        return Math.max(0, pages - 1);
    }

    /** pageCount 总页数（供外部显示"第 x / y 页"）。 */
    public int pageCount() { return maxPage() + 1; }

    /** pageStart 当前页在 days 里的起始下标（含）。 */
    private int pageStart() {
        int perPage = Math.max(1, availCols) * 7;
        int start = days.length - perPage * (page + 1);
        if (start < 0) start = 0;
        return start;
    }

    /** pageEnd 当前页在 days 里的结束下标（不含）。 */
    private int pageEnd() {
        int perPage = Math.max(1, availCols) * 7;
        int end = days.length - perPage * page;
        if (end > days.length) end = days.length;
        if (end < 0) end = 0;
        return end;
    }

    @Override
    protected void onMeasure(int widthSpec, int heightSpec) {
        int w = MeasureSpec.getSize(widthSpec);
        float cw = Ui.dp(getContext(), cellDp) + Ui.dp(getContext(), gapDp);
        int cols = Math.max(1, (int) ((w - Ui.dp(getContext(), 22f)) / cw));
        // 高度：7 行格 + 顶部月份标签 + 底部日期范围
        int h = (int) (7 * cw) + Ui.dp(getContext(), 36f);
        setMeasuredDimension(w, h);
        this.availCols = cols;
    }

    private int availCols = 10;

    /**
     * buildGrid 把当前页的日期段铺成 [col][row] 网格（行 0=周一…6=周日）。
     * 网格按**真实星期**对齐：起始日期落在它真实的星期行，之后的日期顺延，
     * 这样"每列=一周"的语义成立（列顶的月份标签才准）。
     *
     * @return int[cols][7]，值 = days 的下标；-1 = 该格无数据（页首/页尾空位）。
     */
    private int[][] buildGrid() {
        int[][] grid = new int[availCols][7];
        for (int c = 0; c < availCols; c++) for (int r = 0; r < 7; r++) grid[c][r] = -1;

        int start = pageStart(), end = pageEnd();
        if (start >= end) return grid;
        int row = dowOf(dates.length > start ? dates[start] : null);
        int col = 0;
        for (int i = start; i < end && col < availCols; i++) {
            grid[col][row] = i;
            row++;
            if (row >= 7) { row = 0; col++; }
        }
        return grid;
    }

    @Override
    protected void onDraw(Canvas canvas) {
        super.onDraw(canvas);
        float w = getWidth(), h = getHeight();
        if (w <= 0 || h <= 0) return;
        Context c = getContext();
        float cell = Ui.dp(c, cellDp);
        float gap = Ui.dp(c, gapDp);
        float step = cell + gap;
        float leftPad = Ui.dp(c, 20f);   // 左侧星期标签区
        float top = Ui.dp(c, 20f);       // 顶部月份标签区

        // 底格：先画整张空网格，"没数据的天"也占位。
        cellPaint.setColor(Design.TRACK());
        for (int col = 0; col < availCols; col++) {
            for (int row = 0; row < 7; row++) {
                float x = leftPad + col * step;
                float y = top + row * step;
                rf.set(x, y, x + cell, y + cell);
                float r = cell * 0.22f;
                canvas.drawRoundRect(rf, r, r, cellPaint);
            }
        }

        if (days.length == 0) {
            textPaint.setTextAlign(Paint.Align.LEFT);
            canvas.drawText("暂无活跃数据", 0, top + cell, textPaint);
            return;
        }

        int[][] grid = buildGrid();
        int start = pageStart(), end = pageEnd();

        // 最大值取**当前页**（翻页后色彩自适应本页，不会因历史峰值把本页压平）。
        float max = 0;
        for (int i = start; i < end; i++) if (days[i] > max) max = days[i];
        if (max <= 0) max = 1;

        String lastMonth = "";
        for (int col = 0; col < availCols; col++) {
            for (int row = 0; row < 7; row++) {
                int idx = grid[col][row];
                if (idx < 0 || idx >= days.length) continue;
                float x = leftPad + col * step;
                float y = top + row * step;
                cellPaint.setColor(levelColor(days[idx], max, accent));
                rf.set(x, y, x + cell, y + cell);
                float r = cell * 0.22f;
                canvas.drawRoundRect(rf, r, r, cellPaint);

                // 格内标"日"（1..31）：格宽够时才有意义。
                if (cell >= Ui.dp(c, 12f) && idx < dates.length) {
                    String dnum = dayOfMonth(dates[idx]);
                    if (!dnum.isEmpty()) {
                        canvas.drawText(dnum, x + cell / 2f, y + cell * 0.72f, dayPaint);
                    }
                }

                // 月份标签：该列**第一格**（row 最小者）处，月份变化时在列顶画"N月"。
                if (row == 0 && idx < dates.length) {
                    String mon = monthOf(dates[idx]);
                    if (!mon.isEmpty() && !mon.equals(lastMonth)) {
                        lastMonth = mon;
                        textPaint.setTextAlign(Paint.Align.LEFT);
                        canvas.drawText(mon, x, top - Ui.dp(c, 5f), textPaint);
                    }
                }
            }
        }

        // 左侧星期标签（一/三/五/日，隔行画避免拥挤）。
        String[] dows = {"一", "二", "三", "四", "五", "六", "日"};
        textPaint.setTextAlign(Paint.Align.RIGHT);
        for (int row = 0; row < 7; row += 2) {
            float y = top + row * step + cell * 0.75f;
            canvas.drawText(dows[row], leftPad - Ui.dp(c, 3f), y, textPaint);
        }

        // 底部：当前屏的日期范围（翻页后据此确认"这是哪段"）。
        if (start < end && start < dates.length) {
            String a = shortDate(dates[start]);
            int lastIdx = Math.min(end - 1, dates.length - 1);
            String b = shortDate(dates[lastIdx]);
            textPaint.setTextAlign(Paint.Align.LEFT);
            String range = (a.equals(b) ? a : a + " ~ " + b);
            if (pageCount() > 1) {
                range += "　(第 " + (page + 1) + "/" + pageCount() + " 页)";
            }
            canvas.drawText(range, 0, h - Ui.dp(c, 3f), textPaint);
        }
    }

    /** levelColor 按值/max 分 5 档（0 用极淡底，其余用强调色不同透明度）。 */
    private int levelColor(float v, float max, int accent) {
        if (v <= 0) return Design.TRACK();
        float r = v / max;
        if (r < 0.25f) return Design.alpha(accent, 0.25f);
        if (r < 0.5f) return Design.alpha(accent, 0.45f);
        if (r < 0.75f) return Design.alpha(accent, 0.65f);
        return accent;
    }

    /** dowOf 日期串 → 星期索引（0=周一..6=周日）；解析失败返回 0。 */
    private static int dowOf(String date) {
        if (date == null || date.length() < 10) return 0;
        try {
            java.util.Calendar cal = java.util.Calendar.getInstance();
            cal.set(Integer.parseInt(date.substring(0, 4)),
                Integer.parseInt(date.substring(5, 7)) - 1,
                Integer.parseInt(date.substring(8, 10)));
            // Calendar: SUNDAY=1..SATURDAY=7；转 0=周一..6=周日
            int d = cal.get(java.util.Calendar.DAY_OF_WEEK);
            return (d + 5) % 7;
        } catch (Throwable t) {
            return 0;
        }
    }

    /** monthOf 2026-10-16 → "10月"。 */
    private static String monthOf(String date) {
        if (date == null || date.length() < 7) return "";
        try {
            return Integer.parseInt(date.substring(5, 7)) + "月";
        } catch (Throwable t) {
            return "";
        }
    }

    /** dayOfMonth 2026-10-16 → "16"（格内标注）。 */
    private static String dayOfMonth(String date) {
        if (date == null || date.length() < 10) return "";
        try {
            return String.valueOf(Integer.parseInt(date.substring(8, 10)));
        } catch (Throwable t) {
            return "";
        }
    }

    /** shortDate 2026-10-16 → "10-16"。 */
    private static String shortDate(String date) {
        if (date == null) return "";
        int i = date.indexOf('-');
        return (i >= 0 && date.length() >= i + 6) ? date.substring(i + 1) : date;
    }
}