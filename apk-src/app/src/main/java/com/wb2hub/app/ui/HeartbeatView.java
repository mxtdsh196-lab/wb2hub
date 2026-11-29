// HeartbeatView.java — 请求心跳条（"|||||"），2.54 新增。
//
// ── 为什么需要 ──────────────────────────────────────────────────────────
//
// 面板已有累计成功率，但**累计值掩盖时序**：一个号"总体 95% 成功"可能是
// "一直稳，刚连挂 3 次"。用户真正要看的是**最近**稳不稳 —— 这是 uptime-kuma /
// one-api 的经典 heartbeat 条形图要解决的问题。
//
// ── 视觉 ────────────────────────────────────────────────────────────────
//
//   每根竖条 = 一次请求（最新的在最右）。颜色三态：
//     绿 = 成功；红 = 确定性失败（4xx/5xx）；灰 = 传输中断/无结论（非账号故障）
//   没数据的位置留空（不做"假设成功"的填充，避免误导）。
//
// ── 对齐 uptime-kuma 的观感 ─────────────────────────────────────────────
//
//   条宽固定、间隔一致；整条居中；容器高度自适应。自绘 View 而非一排 TextView，
//   避免几十个子视图的测量/布局开销（心跳可达 50 根）。
package com.wb2hub.app.ui;

import android.content.Context;
import android.graphics.Canvas;
import android.graphics.Paint;
import android.graphics.RectF;
import android.view.View;

import java.util.List;

public class HeartbeatView extends View {

    /** 心跳数据：1=成功，0=失败（与 /v1/stats 的 heartbeat 字段同序）。 */
    private int[] beats = new int[0];
    /** miss 同长：1=该次是"传输中断/无结论"（画灰，不画红）。 */
    private int[] miss = new int[0];

    private final Paint p = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final RectF rf = new RectF();

    /** barW 条宽（dp），gap 条间距（dp）。 */
    private final float barWDp = 4f;
    private final float gapDp = 3f;

    public HeartbeatView(Context c) {
        super(c);
        setWillNotDraw(false);
    }

    /**
     * setData 更新心跳序列。
     *
     * @param beats 0/1 序列（最新在末尾）；null / 空则画"暂无数据"。
     * @param miss  与 beats 同长的 0/1 序列（1=传输中断）；可为 null。
     */
    public void setData(List<Integer> beats, List<Integer> miss) {
        if (beats == null || beats.isEmpty()) {
            this.beats = new int[0];
            this.miss = new int[0];
        } else {
            int n = beats.size();
            this.beats = new int[n];
            this.miss = new int[n];
            for (int i = 0; i < n; i++) {
                Integer b = beats.get(i);
                this.beats[i] = (b != null && b != 0) ? 1 : 0;
                if (miss != null && i < miss.size()) {
                    Integer mm = miss.get(i);
                    this.miss[i] = (mm != null && mm != 0) ? 1 : 0;
                }
            }
        }
        requestLayout();
        invalidate();
    }

    @Override
    protected void onMeasure(int widthSpec, int heightSpec) {
        // 高度：条高 + 上下留白。条本身画成接近正方的小竖条。
        int h = Ui.dp(getContext(), 22f);
        int w = MeasureSpec.getSize(widthSpec);
        setMeasuredDimension(w, h);
    }

    @Override
    protected void onDraw(Canvas canvas) {
        super.onDraw(canvas);
        int n = beats.length;
        Context c = getContext();
        float barW = Ui.dp(c, barWDp);
        float gap = Ui.dp(c, gapDp);
        float h = getHeight() - Ui.dp(c, 4f);
        float top = Ui.dp(c, 2f);

        if (n == 0) {
            p.setColor(Design.TEXT_TERTIARY());
            p.setTextSize(Ui.sp(c, Design.FS_MICRO));
            p.setTextAlign(Paint.Align.LEFT);
            canvas.drawText("暂无请求心跳", 0, getHeight() * 0.7f, p);
            return;
        }

        float totalW = n * barW + (n - 1) * gap;
        // 从右往左排（最新在右），整体靠左对齐；超出宽度的部分从最旧开始截断。
        float maxW = getWidth();
        float startX = 0f;
        if (totalW > maxW) {
            startX = 0f; // 条太多：只画能放下的最后若干条
        }
        // 计算可绘制的起始索引（保留最新的）
        int skip = 0;
        while (n - skip > 0 && (n - skip) * barW + (n - skip - 1) * gap > maxW) {
            skip++;
        }
        for (int i = skip; i < n; i++) {
            int idx = i - skip;
            float left = startX + idx * (barW + gap);
            rf.set(left, top, left + barW, top + h);
            int color;
            if (beats[i] == 1) {
                color = Design.OK();                       // 成功
            } else if (miss[i] == 1) {
                color = Design.MUTED();                    // 传输中断/无结论
            } else {
                color = Design.DANGER();                   // 确定性失败
            }
            p.setColor(color);
            float r = barW * 0.35f;
            canvas.drawRoundRect(rf, r, r, p);
        }
    }
}