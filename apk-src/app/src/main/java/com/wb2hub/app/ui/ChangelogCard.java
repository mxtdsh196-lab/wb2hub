// ChangelogCard.java —更新日志渲染（3.13）。
//
//两处复用，所以拆成静态方法而不是一个页面类：
//
// buildRecent() →介绍页底部：只列最近 RECENT_COUNT版 +「查看完整历史」按钮
// block() →单个版本块：历史页逐版渲染（介绍页也用它）
//
// ──交互设计（为什么这样）──────────────────────────────────────────────
//
//1. **每个版本块单独折叠**，最新一版默认展开。用户90%的时间只关心
// "这版改了什么"，少数时候才翻历史。
//
//2. **折叠头始终显示一句话概述**（summary），不是只显示版本号 ——
//不展开也知道那版干了什么，减少无谓点击。
//
//3. **整张卡不再做第二层折叠**。3.13第一版做过"整卡收起 +内部逐版折叠"
//两层，实测太绕：要看内容得点两次，而且第一层收起后统计信息（共几版）
//反而比内容更显眼。现在只有一层 ——版本块折叠，卡头常驻。
//
//4.标签（修复/新增/优化）用小药丸，颜色区分。这不是装饰：一屏十几条时，
//颜色比读文字更快分辨"这版主要是修 bug还是加功能"。
//
// ──可折叠怎么实现 ────────────────────────────────────────────────────
//
//不用 ExpandableListView（要 adapter、要处理 child点击，为一张卡引一套
//控件不划算），直接 setVisibility(GONE/VISIBLE)。内容一次构建好 ——
//日志总量是纯文本，构建开销可忽略，比懒加载简单且没有状态 bug。
package com.wb2hub.app.ui;

import android.content.Context;
import android.text.SpannableStringBuilder;
import android.text.Spanned;
import android.text.style.ForegroundColorSpan;
import android.text.style.StyleSpan;
import android.text.style.TypefaceSpan;
import android.view.Gravity;
import android.view.View;
import android.widget.LinearLayout;
import android.widget.TextView;

import java.util.List;

public final class ChangelogCard {

 private ChangelogCard() {}

 /**
 * buildRecent介绍页用的卡片：最近 N版 +完整历史入口。
 *
 * @param onOpenAll点「查看完整历史」的回调（由 AboutPage转给 MainActivity）
 */
 public static View buildRecent(Context c, View.OnClickListener onOpenAll) {
 LinearLayout card = Ui.card(c);

 // ──卡头：标题 +统计 ────────────────────────────────────────────
 LinearLayout head = Ui.row(c);
 head.setGravity(Gravity.CENTER_VERTICAL);
 head.addView(Ui.heading(c, "更新日志"));

 TextView stat = Ui.text(c,
 "最近 " + Changelog.RECENT_COUNT + "版 ·共 " + Changelog.count() + "版",
 Design.FS_MICRO, Design.TEXT_SECONDARY());
 LinearLayout.LayoutParams statLp = Ui.lp(
 LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT);
 statLp.leftMargin = Ui.dp(c, Design.GAP_SM);
 head.addView(stat, statLp);
 card.addView(head);

 // ──最近 N版 ────────────────────────────────────────────────────
 LinearLayout box = Ui.column(c);
 box.setPadding(0, Ui.dp(c, Design.GAP_SM),0,0);
 List<Changelog.Version> recent = Changelog.recent(Changelog.RECENT_COUNT);
 for (int i =0; i < recent.size(); i++) {
 //只有第一条（最新）默认展开。
 //★3.15：间隔用块自己的下边距，不用独立 gap视图 ——理由同历史页
 //（gap在被隐藏的块旁边会留下孤儿空白）。
 View blk = block(c, recent.get(i), i ==0);
 LinearLayout.LayoutParams blp = Ui.lp(
 LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
 blp.bottomMargin = (i == recent.size() -1) ?0 : Ui.dp(c, Design.GAP_SM);
 box.addView(blk, blp);
 }
 card.addView(box);

 // ──完整历史入口 ────────────────────────────────────────────────
 //
 //只有确实还有更早的版本时才显示这个按钮 ——全部摊开时再给个"查看全部"
 //会点进去发现没多东西，属于假入口。
 if (Changelog.count() > recent.size()) {
 TextView more = Ui.text(c,
 "查看完整历史（共 " + Changelog.count() + "版，支持版本跳转）›",
 Design.FS_SMALL, Design.ACCENT());
 more.setGravity(Gravity.CENTER);
 more.setPadding(0, Ui.dp(c, Design.GAP +2f),0, Ui.dp(c, Design.GAP_SM));
 Ui.tappable(more);
 more.setOnClickListener(onOpenAll);
 card.addView(more);
 }

 return card;
 }

 /**
 * block单个版本块：折叠头（版本号 +日期 +概述）+可收起正文。
 *
 * @param expanded初始是否展开
 */
 public static View block(Context c, Changelog.Version v, boolean expanded) {
 LinearLayout box = Ui.column(c);
 //版本块用浅底区分层级：卡片是白面，内缩一层用 FIELD_BG，
 // "一版一块"的边界不画线也能看出来。
 box.setBackground(Ui.solid(Design.FIELD_BG(), Design.RADIUS_CHIP, c));
 int pad = Ui.dp(c, Design.GAP_SM +2);
 box.setPadding(pad, pad, pad, pad);

 // ──折叠头 ──────────────────────────────────────────────────────
 LinearLayout head = Ui.row(c);
 head.setGravity(Gravity.CENTER_VERTICAL);

 head.addView(Ui.badge(c, v.name, Design.ACCENT()));

 TextView date = Ui.text(c, v.date, Design.FS_MICRO, Design.TEXT_SECONDARY());
 LinearLayout.LayoutParams dateLp = Ui.lp(
 LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT);
 dateLp.leftMargin = Ui.dp(c, Design.GAP_SM);
 head.addView(date, dateLp);

 //概述：weight=1，最多两行（宁可撑高也别截断成"…"，摘要本身就是信息）
 TextView summary = Ui.text(c, v.summary, Design.FS_MICRO, Design.TEXT_PRIMARY());
 summary.setMaxLines(2);
 LinearLayout.LayoutParams sumLp = Ui.lpw(1f,
 LinearLayout.LayoutParams.WRAP_CONTENT);
 sumLp.leftMargin = Ui.dp(c, Design.GAP_SM);
 head.addView(summary, sumLp);

 TextView arrow = Ui.text(c, expanded ? "▾" : "▸",
 Design.FS_MICRO, Design.TEXT_SECONDARY());
 head.addView(arrow);

 box.addView(head);

 // ──正文 ────────────────────────────────────────────────────────
 LinearLayout body = Ui.column(c);
 body.setPadding(0, Ui.dp(c, Design.GAP_SM),0,0);
 // ★3.17：序号只数**正式条目**，注条目不占号。
 //
 //截图暴露的问题：原来直接用循环下标当序号，而注条目也在循环里 ——
 //于是序号跳成1、4、6，看着像漏了东西。
 //序号的意义是"这一版共有几条改动"，注不是改动项，不该占号。
 String prevTag = null;
 int seq =0;
 for (int i =0; i < v.entries.size(); i++) {
 Changelog.Entry e = v.entries.get(i);
 boolean isNote = (e.tag == null);
 if (!isNote) seq++;
 boolean showTag = e.tag != null && !e.tag.equals(prevTag);
 body.addView(entryRow(c, e, isNote ?0 : seq, showTag));
 prevTag = e.tag;
 }
 body.setVisibility(expanded ? View.VISIBLE : View.GONE);
 box.addView(body);

 Ui.tappable(head);
 head.setOnClickListener(view -> {
 boolean show = body.getVisibility() != View.VISIBLE;
 body.setVisibility(show ? View.VISIBLE : View.GONE);
 arrow.setText(show ? "▾" : "▸");
 });

 return box;
 }

 /**
 * entryRow一条更新：左侧栏（序号或「注」）+行内标记 +可选标签。
 *
 * ──为什么加序号 ──────────────────────────────────────────────────
 *
 *一个版本下常有四五条，滚到底再回看时很难说"我读到第几条了"。
 *序号是最轻的定位手段 ——不加分割线、不加缩进层级，只给一个数。
 *
 * ──「注」为什么占序号那一列 ──────────────────────────────────────
 *
 *tag为 null的条目是**补充说明**（为什么这样做 /限制在哪 /踩坑记录），
 *不是独立的改动项。第一版把「注」做成药丸放在正文前面，
 *结果它的正文比正式条目往右缩了 ——两种缩进在同一个列表里很乱。
 *
 *现在让「注」字**顶替**序号占位，两者同宽，正文左边缘对齐成一根轴。
 */
 private static View entryRow(Context c, Changelog.Entry e, int index, boolean showTag) {
 LinearLayout row = Ui.row(c);
 row.setGravity(Gravity.TOP);
 row.setPadding(0, Ui.dp(c, Design.GAP_XS),0, Ui.dp(c, Design.GAP_XS));

 //序号列兼作备注标记。
 //
 //第一版把「注」放在正文前面加一个药丸，结果注条目的正文比正式条目
 //往右缩了两三个字 ——同一个列表里两种缩进，扫读时很乱。
 //
 //现在：正式条目这一列是序号，备注条目这一列就是「注」字本身。
 //两者同宽（16dp），正文的起始 x坐标完全一致，视觉上是一根对齐的轴。
 //
 //★3.17：序号颜色从「次要色」提到**主色**、并加粗。
 //原先用次要色，截图里淡得像几个灰点，根本看不出是编号。
 //序号是结构标记不是装饰，该比正文更容易被扫到。
 boolean isNote = (e.tag == null);
 TextView gutter;
 if (isNote) {
 gutter = Ui.text(c, "注", Design.FS_MICRO, Design.WARN());
 } else {
 gutter = Ui.text(c, String.valueOf(index),
 Design.FS_MICRO, Design.TEXT_PRIMARY());
 gutter.setTypeface(gutter.getTypeface(), android.graphics.Typeface.BOLD);
 gutter = Ui.tnum(gutter);
 }
 row.addView(gutter, Ui.lp(Ui.dp(c,16f), LinearLayout.LayoutParams.WRAP_CONTENT));

 LinearLayout col = Ui.column(c);
 LinearLayout.LayoutParams colLp = Ui.lpw(1f, LinearLayout.LayoutParams.WRAP_CONTENT);
 colLp.leftMargin = Ui.dp(c, Design.GAP_SM -4);
 row.addView(col, colLp);

 TextView txt = Ui.text(c, "", Design.FS_SMALL,
 isNote ? Design.TEXT_SECONDARY() : Design.TEXT_PRIMARY());
 txt.setText(renderInline(e.text));
 txt.setLineSpacing(Ui.dp(c,3f),1f);
 txt.setTextIsSelectable(true);
 col.addView(txt);

 //标签只在「这一类改动开始时」显示一次（调用方判断 showTag），
 //同一组里的根因 /修法 /验证共享一个标签。
 if (showTag) {
 TextView tag = Ui.badge(c, e.tag, tagColor(e.tag));
 LinearLayout.LayoutParams tagLp = Ui.lp(
 LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT);
 tagLp.leftMargin = Ui.dp(c,16f + Design.GAP_SM -4);
 tagLp.topMargin = Ui.dp(c,3);
 row.addView(tag, tagLp);
 }

 return row;
 }
 /** tagColor标签配色（语义色，已过对比度）。 */
 private static int tagColor(String tag) {
 switch (tag) {
 case "修复": return Design.DANGER();
 case "新增": return Design.OK();
 case "优化": return Design.INFO();
 case "安全": return Design.WARN();
 default: return Design.TEXT_SECONDARY();
 }
 }

 /**
 * renderInline把 **粗体**与 `代码`渲染成 Spannable。
 *
 *手扫状态机：遇到 **就切粗体开关，遇到 `就切等宽开关，其余原样累积。
 *未闭合的标记按"就当普通字符"处理（不吞内容）——日志是自己写的，
 *真漏了闭合符也不该整段消失。
 */
 static CharSequence renderInline(String src) {
 SpannableStringBuilder out = new SpannableStringBuilder();
 boolean bold = false;
 boolean code = false;
 int boldStart = -1;
 int codeStart = -1;

 int i =0;
 while (i < src.length()) {
 // **粗体开关
 if (i +1 < src.length() && src.charAt(i) == '*' && src.charAt(i +1) == '*') {
 if (bold) {
 if (boldStart >=0) {
 out.setSpan(new StyleSpan(android.graphics.Typeface.BOLD),
 boldStart, out.length(), Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
 out.setSpan(new ForegroundColorSpan(Design.ACCENT_DEEP()),
 boldStart, out.length(), Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
 }
 } else {
 boldStart = out.length();
 }
 bold = !bold;
 i +=2;
 continue;
 }
 // `等宽开关
 if (src.charAt(i) == '`') {
 if (code) {
 if (codeStart >=0) {
 out.setSpan(new TypefaceSpan("monospace"),
 codeStart, out.length(), Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
 out.setSpan(new ForegroundColorSpan(Design.INFO()),
 codeStart, out.length(), Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
 }
 } else {
 codeStart = out.length();
 }
 code = !code;
 i +=1;
 continue;
 }
 out.append(src.charAt(i));
 i +=1;
 }
 //未闭合时不设 span：样式只影响已闭合部分，不会"后半段突然全变粗"。
 return out;
 }
}