// ChangelogPage.java —完整更新历史页 +搜索（3.14）。
//
// ──为什么把横滑药丸换成搜索 ──────────────────────────────────────────
//
//3.13做的是"一行横排版本号药丸，横滑 +点击跳转"。实测问题：
//版本到39个时，一行要滑很远才能找到旧版本；而且**只能按版本号找** ——
//用户想找"qoder那次修复"或"夜间模式"时，版本号帮不上忙。
//
//现在改为：
//1. **搜索框**：一个输入框同时支持版本号（`3.12`）与关键词（`qoder` / `夜间模式`）。
//输入即过滤，命中项高亮，并显示"第 N个命中 /共 M"。
//2. **上一条 /下一条**按钮：命中多项时逐个跳，不用反复改搜索词。
//3. **快捷标签**：搜索框下面给几个高频词（修复/新增/优化 +最近几个版本号），
//点一下即填。省得打字，也起到"提示能搜什么"的作用。
//
//为什么不保留横滑药丸：搜索框已经覆盖"按版本号跳"这个需求（输 `3.12`），
//两条入口做同一件事只会让界面更挤。**一个功能一个入口。**
//
// ──匹配规则 ──────────────────────────────────────────────────────────
//
//-版本号：忽略大小写与前缀 `v`，`3.1`能匹配 `3.12`（前缀匹配，方便少打一位）
//-关键词：在版本概述 +每条正文 +标签里找，忽略大小写
//-空查询：不过滤，显示全部
package com.wb2hub.app.ui;

import android.content.Context;
import android.text.Editable;
import android.text.TextWatcher;
import android.view.Gravity;
import android.view.View;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

import com.wb2hub.app.MainActivity;

import java.util.ArrayList;
import java.util.List;

public class ChangelogPage extends Page {

 /** scroll本页的滚动容器（跳转需要它）。 */
 private ScrollView scroll;

 /** anchors版本号 ->块视图，用于滚动定位。 */
 private final java.util.Map<String, View> anchors = new java.util.HashMap<>();

 /** blocks全部版本块（与 Changelog.all()同序），过滤时统一显隐。 */
 private final java.util.List<View> blocks = new ArrayList<>();

 /** versions与 blocks一一对应，用于判断某块是否命中。 */
 private final java.util.List<Changelog.Version> versions = new ArrayList<>();

 /** emptyHint无结果时的提示条。 */
 private TextView emptyHint;

 /** hitInfo命中计数条（"第1个命中 /共5"）。 */
 private TextView hitInfo;

 /** currentHit当前跳到了第几个命中（-1表示还没跳）。 */
 private int currentHit = -1;

 /** hits当前命中集合（版本号列表）。 */
 private final List<String> hits = new ArrayList<>();

 @Override
 public String title() { return "更新日志"; }

 public ChangelogPage(MainActivity host) {
 super(host);
 }

 @Override
 protected View build(Context c) {
 LinearLayout page = Ui.column(c);
 int p = Ui.dp(c, Design.PAD_PAGE);
 page.setPadding(p, p, p, Ui.dp(c,26f));

 page.addView(searchCard(c));
 page.addView(Ui.gap(c, Design.GAP));

 //全量版本块（一次建完，不做懒加载 ——见下方 jumpTo注释）
 //
 // ★3.15：**间隔改成每块自己的下边距，不再用独立的间隔视图**。
 //
 //原来是这样：
 // for (...) { page.addView(block); page.addView(Ui.gap(...)); }
 //
 //过滤时只 setVisibility(GONE)了 block，**gap还留在树里占位** →
 //隐藏90个版本就留下90个间隔 →中间一串空白，列表看起来被「打散」了。
 //
 //用下边距代替的好处：一个视图只管一件事 ——块可见时边距生效，
 //块 GONE时边距跟着一起消失，不会出现孤儿占位。
 for (Changelog.Version v : Changelog.all()) {
 View block = ChangelogCard.block(c, v, false);
 anchors.put(v.name, block);
 versions.add(v);
 blocks.add(block);
 LinearLayout.LayoutParams blp = Ui.lp(
 LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
 blp.bottomMargin = Ui.dp(c, Design.GAP_SM);
 page.addView(block, blp);
 }

 //无结果提示（默认隐藏）
 emptyHint = Ui.text(c, "没有匹配的版本。试试搜 `3.12`或 `qoder`。",
 Design.FS_SMALL, Design.TEXT_SECONDARY());
 emptyHint.setGravity(Gravity.CENTER);
 emptyHint.setPadding(0, Ui.dp(c, Design.GAP_LG),0, Ui.dp(c, Design.GAP_LG));
 emptyHint.setVisibility(View.GONE);
 page.addView(emptyHint);

 scroll = new ScrollView(c);
 scroll.setClipToPadding(false);
 scroll.addView(page);
 return scroll;
 }

 // ──搜索区 ──────────────────────────────────────────────────────────

 private View searchCard(Context c) {
 LinearLayout card = Ui.card(c);

 LinearLayout head = Ui.row(c);
 head.setGravity(Gravity.CENTER_VERTICAL);
 head.addView(Ui.heading(c, "搜索"));
 head.addView(Ui.spacer(c));
 head.addView(Ui.text(c, "共 " + Changelog.count() + "版",
 Design.FS_MICRO, Design.TEXT_SECONDARY()));
 card.addView(head);

 // ──输入框 ────────────────────────────────────────────────────
 EditText box = new EditText(c);
 box.setHint("版本号或关键词，如3.12 / qoder /夜间模式");
 box.setHintTextColor(Design.TEXT_SECONDARY());
 box.setTextColor(Design.TEXT_PRIMARY());
 box.setTextSize(Design.FS_SMALL);
 box.setSingleLine(true);
 box.setBackground(Ui.solid(Design.FIELD_BG(), Design.RADIUS_INPUT, c));
 box.setPadding(Ui.dp(c,12f), Ui.dp(c,10f), Ui.dp(c,12f), Ui.dp(c,10f));
 LinearLayout.LayoutParams boxLp = Ui.lp(
 LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
 boxLp.topMargin = Ui.dp(c, Design.GAP_SM);
 card.addView(box, boxLp);

 // ──命中计数 +上一条/下一条 ──────────────────────────────────
 LinearLayout nav = Ui.row(c);
 nav.setGravity(Gravity.CENTER_VERTICAL);
 LinearLayout.LayoutParams navLp = Ui.lp(
 LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
 navLp.topMargin = Ui.dp(c, Design.GAP_SM);

 hitInfo = Ui.text(c, "", Design.FS_MICRO, Design.TEXT_SECONDARY());
 nav.addView(hitInfo);
 nav.addView(Ui.spacer(c));

 //上一条/下一条：只在有命中时才可用（无命中时置灰）。
 //用文字按钮而不是箭头图标 ——这里要看得懂（"上一条"比‹更明确）。
 TextView prev = Ui.text(c, "上一条", Design.FS_MICRO, Design.ACCENT());
 prev.setPadding(Ui.dp(c,10f), Ui.dp(c,6f), Ui.dp(c,10f), Ui.dp(c,6f));
 Ui.tappable(prev);
 prev.setOnClickListener(v -> step(-1));

 TextView next = Ui.text(c, "下一条", Design.FS_MICRO, Design.ACCENT());
 next.setPadding(Ui.dp(c,10f), Ui.dp(c,6f), Ui.dp(c,10f), Ui.dp(c,6f));
 Ui.tappable(next);
 next.setOnClickListener(v -> step(1));

 LinearLayout.LayoutParams btnLp = Ui.lp(
 LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT);
 btnLp.leftMargin = Ui.dp(c, Design.GAP_XS);
 nav.addView(prev, btnLp);
 nav.addView(next, btnLp);
 card.addView(nav, navLp);

 // ──快捷标签 ──────────────────────────────────────────────────
 //
 //这些不是"装饰性标签"，是**可搜内容的提示**：新用户不知道该搜什么，
 //点一下就知道能按这些维度找。
 LinearLayout chips = Ui.row(c);
 chips.setGravity(Gravity.CENTER_VERTICAL);

 LinearLayout.LayoutParams chipsLp = Ui.lp(
 LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
 chipsLp.topMargin = Ui.dp(c, Design.GAP_SM);

 String[] quick = {"修复", "新增", "优化", "qoder", "trae", "夜间模式",
 Changelog.latestName(), "3.05", "2.97"};
 for (String q : quick) {
 TextView chip = Ui.badge(c, q, Design.ACCENT());
 chip.setPadding(Ui.dp(c,10f), Ui.dp(c,5f), Ui.dp(c,10f), Ui.dp(c,5f));
 Ui.tappable(chip);
 chip.setOnClickListener(v -> {
 box.setText(q);
 box.setSelection(box.getText().length());
 });
 LinearLayout.LayoutParams chipLp = Ui.lp(
 LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT);
 chipLp.rightMargin = Ui.dp(c, Design.GAP_XS +2);
 chips.addView(chip, chipLp);
 }

 //快捷标签会超出一行 →横滑。不用 FlowLayout换行：永远一行更省高度，
 //而且这些词是"看一眼挑一个"，不需要一次全看到。
 android.widget.HorizontalScrollView hs = new android.widget.HorizontalScrollView(c);
 hs.setHorizontalScrollBarEnabled(false);
 hs.addView(chips);
 card.addView(hs, chipsLp);

 //★3.15：横滑容器**初始位置重置到最左**。
 //
 //截图里第一个标签显示成 "der"（"qoder"的后半截）——这不是渲染问题，
 //是 HorizontalScrollView在内容宽度变化/焦点迁移后把滚动位置留在了中间。
 //每次重建时显式归零，避免"打开就发现左边少了一截"。
 hs.post(() -> hs.scrollTo(0,0));

 // ──输入监听 ──────────────────────────────────────────────────
 box.addTextChangedListener(new TextWatcher() {
 @Override public void beforeTextChanged(CharSequence s, int a, int b, int cc) {}
 @Override public void onTextChanged(CharSequence s, int a, int b, int cc) {}
 @Override public void afterTextChanged(Editable s) {
 applyFilter(s.toString());
 }
 });

 // ──键盘弹出时把搜索卡滚到可见位置（3.15）─────────────────────
 //
 //问题：搜索框在页面最上方，键盘弹出后可视区只剩上半屏，
 //而焦点框常被顶到键盘边缘甚至被挡住 ——用户看不见自己在打什么。
 //
 //为什么要手动滚而不是靠 windowSoftInputMode="adjustResize"：
 // adjustResize只保证「布局被压缩到键盘上方」，**不会**主动把焦点控件
 //滚进可视区。ScrollView自己有个 requestChildRectangleOnScreen的默认行为，
 //但它在「控件本来就在上半屏、不需要滚」的判断下不会动，
 //而此时键盘已经把可视区压得很小 ——判断依据与用户预期不一致。
 //
 //做法：焦点变化时 post一帧（等键盘动画把高度让出来），
 //再把搜索卡滚到顶部。留一点余量，别贴边。
 box.setOnFocusChangeListener((v, hasFocus) -> {
 if (!hasFocus || scroll == null) return;
 scroll.post(() -> scroll.smoothScrollTo(0,0));
 });

 return card;
 }

 /**
 * applyFilter按查询词过滤版本块，并重算命中集合。
 *
 *空查询 →全部显示，隐藏"上一条/下一条"（没有"命中"的概念）。
 */
 private void applyFilter(String raw) {
 String q = raw == null ? "" : raw.trim();
 boolean all = q.isEmpty();

 hits.clear();
 for (int i =0; i < versions.size(); i++) {
 Changelog.Version v = versions.get(i);
 boolean match = all || matches(v, q);
 blocks.get(i).setVisibility(match ? View.VISIBLE : View.GONE);
 if (match) hits.add(v.name);
 }

 currentHit = -1;
 emptyHint.setVisibility(!all && hits.isEmpty() ? View.VISIBLE : View.GONE);

 if (all) {
 hitInfo.setText("");
 return;
 }
 hitInfo.setText(hits.isEmpty()
 ? "无命中"
 : "共 " + hits.size() + "版命中");
 //只命中一个时直接跳过去 ——省一次点击。多个时等用户按"下一条"。
 if (hits.size() ==1) {
 step(1);
 }
 }

 /**
 * matches判断某版本是否命中查询词。
 *
 *规则：版本号前缀匹配（`3.1`能命中`3.12`），或关键词出现在概述/正文/标签里。
 *大小写不敏感；查询词前面的 `v`会被去掉（用户可能写 `v3.12`）。
 */
 static boolean matches(Changelog.Version v, String query) {
 String q = query.trim().toLowerCase();
 if (q.isEmpty()) return true;
 if (q.startsWith("v")) q = q.substring(1);

 //①版本号前缀匹配
 if (v.name.toLowerCase().startsWith(q)) return true;

 //②概述
 if (v.summary.toLowerCase().contains(q)) return true;

 //③正文与标签
 for (Changelog.Entry e : v.entries) {
 if (e.text.toLowerCase().contains(q)) return true;
 if (e.tag != null && e.tag.toLowerCase().contains(q)) return true;
 }
 return false;
 }

 /**
 * step在命中集合里前后移动一格并滚动过去。
 *
 * @param dir -1上一条，+1下一条
 */
 private void step(int dir) {
 if (hits.isEmpty()) return;
 if (currentHit <0) {
 currentHit = dir >0 ?0 : hits.size() -1;
 } else {
 currentHit = (currentHit + dir + hits.size()) % hits.size();
 }
 String name = hits.get(currentHit);
 jumpTo(name);
 //把版本块展开（原来可能是收起的）——搜到了却看不见内容等于没搜到。
 View block = anchors.get(name);
 if (block instanceof LinearLayout) {
 expandBlock((LinearLayout) block);
 }
 hitInfo.setText("第 " + (currentHit +1) + " / " + hits.size() + "个命中");
 }

 /** expandBlock把某个版本块的正文展开（若尚未展开）。 */
 private void expandBlock(LinearLayout block) {
 //块结构：head(0) + body(1)。body是 column。
 if (block.getChildCount() <2) return;
 View body = block.getChildAt(1);
 if (body.getVisibility() == View.VISIBLE) return;
 body.setVisibility(View.VISIBLE);
 //折叠头上的箭头是 head的最后一个子视图。
 View head = block.getChildAt(0);
 if (head instanceof LinearLayout) {
 LinearLayout h = (LinearLayout) head;
 if (h.getChildCount() >0) {
 View arrow = h.getChildAt(h.getChildCount() -1);
 if (arrow instanceof TextView) ((TextView) arrow).setText("▾");
 }
 }
 }

 /**
 * jumpTo滚到指定版本块。
 *
 *滚动量按块视图的 getTop()算。本页所有版本块一开始就全部构建（不做懒加载），
 *所以高度都已确定，getTop()是有效值 ——这正是"不做懒加载"的理由。
 */
 private void jumpTo(String name) {
 View target = anchors.get(name);
 if (target == null || scroll == null) return;
 //留8dp余量：正好顶格会显得贴边，像"跳错位置"。
 int offset = Ui.dp(ctx,8f);
 final int y = Math.max(0, target.getTop() - offset);
 scroll.smoothScrollTo(0, y);
 }
}