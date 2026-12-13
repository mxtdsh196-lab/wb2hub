# WB2Hub UI 回归测试（Robolectric，JVM 内跑真实 Android framework）

## 为什么需要它

单元测试跑不了 UI 崩溃。`EnvCardView` 那次启动闪退（`IllegalStateException:
The specified child already has a parent`）就是典型：**静态审查完全看不出来**
—— 因为 bug 是"同一 View 被 addView 两次"的运行时契约违反，只有真的把
`MainActivity.onCreate()` 执行一遍才会暴露。

Robolectric 在 JVM 里加载真实的 Android 14 framework 实现，可以直接
`buildActivity(MainActivity.class).create()`，**不需要模拟器、不需要真机**，
几秒出结果。这是本工程唯一能在 CI/沙箱里挡住这类崩溃的手段。

## 跑法

```bash
cd apk-src/regress
mvn test
```

首次运行需要联网下载 Robolectric 的 `android-all-instrumented` 依赖（约 150MB）。
沙箱/离线环境见下面的"离线准备"。

### 成功输出

```
>>> MainActivity OK
>>> pages.length = 5
>>> page[0] built, nodes=70 class=DashboardPage
>>> page[1] built, nodes=22 class=AccountsPage
>>> page[2] built, nodes=114 class=TasksPage
>>> page[3] built, nodes=49 class=DebugPage
>>> page[4] built, nodes=55 class=SettingsPage
>>> page[0] measure+layout OK, nodes=70 class=DashboardPage
...
>>> measure+layout OK, total nodes=310
```

`nodes` 是视图树节点数。**这个数字突然掉到 0 或明显变小，说明某个页面
构建提前中断了** —— 比只看"测试通过"更有信息量。

## 测试覆盖了什么

| 检查项 | 能挡住的问题 |
|---|---|
| `MainActivity.onCreate/start/resume` | 启动路径上的任何异常（主题、资源、空指针） |
| 5 个页面 `view()` 强制构建 | 各页 `build()` 里的崩溃（懒加载，启动时只建 Dashboard） |
| 每页根视图 `measure` + `layout` | `onMeasure`/`onLayout`/`onDraw` 里的崩溃（BottomNav 的 insets、HealthRingView 的绘制） |
| 视图树节点计数 | 某分支静默 return 导致的"页面空白" |

### 为什么对页面根视图 layout，而不是对 decorView

早先的版本对 `a.getWindow().getDecorView()` 做 measure/layout，在 Robolectric
下会报：

```
NullPointerException: Cannot invoke "ViewRootImpl.requestInvalidateRootRenderNode()"
  because the return value of "DecorView.getViewRootImpl()" is null
  at com.android.internal.policy.DecorView.onLayout(DecorView.java:803)
```

这是 **Robolectric 的环境限制**（没有真实 `ViewRootImpl`），不是被测 UI 的问题 ——
但它会以"测试失败"的形式出现，反而掩盖真正的 bug。改成对每个页面根视图 measure/layout
后，同样会递归走完所有子 View 的 `onMeasure`/`onLayout`/`onDraw`，覆盖目标不变，
且不再误报。

## 离线准备（沙箱无外网时）

Robolectric 会从 Maven 中央仓库拉 `android-all-instrumented`。走不通时手工准备：

```bash
# 1. 下载（阿里云镜像）
curl -O https://maven.aliyun.com/repository/public/org/robolectric/\
android-all-instrumented/14-robolectric-10818077-i4/\
android-all-instrumented-14-robolectric-10818077-i4.jar

# 2. 放到扁平目录（注意：不是 Maven 仓库布局，是平铺的）
mkdir -p /tmp/robo/deps
mv android-all-instrumented-*.jar /tmp/robo/deps/

# 3. pom.xml 的 surefire argLine 加：
#    -Drobolectric.offline=true -Drobolectric.dependency.dir=/tmp/robo/deps
```

另外 `androidx.test:monitor` / `androidx.tracing:tracing` 在腾讯云镜像里只有
AAR 打包（`.aar`），Maven 按 jar 依赖会解析失败。解法是解出 `classes.jar` 再
用 `mvn install:install-file` 装进本地仓库：

```bash
unzip -p monitor-1.6.0.aar classes.jar > monitor-1.6.0.jar
mvn install:install-file -Dfile=monitor-1.6.0.jar \
  -DgroupId=androidx.test -DartifactId=monitor -Dversion=1.6.0 -Dpackaging=jar
```

## 局限

- **Robolectric 的 shadow 实现与真机行为有差异**。它擅长抓"逻辑错误"（重复
  addView、空指针、数组越界），但抓不到 ROM 特有的问题（厂商改的窗口管理、
  图形驱动）。真机验证仍然必需。
- 布局尺寸是模拟的，不反映真实屏幕上的视觉问题（重叠、截断）。
- **不覆盖 `GatewayService`**：前台服务 + 进程 fork 在 Robolectric 下无意义，
  那条路径靠真机验证。
