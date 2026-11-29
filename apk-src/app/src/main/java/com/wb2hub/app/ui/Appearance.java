// Appearance.java — 外观偏好（自定义背景图 + 遮罩强度），2.67 新增。
//
// ── 为什么要"遮罩强度"而不是直接铺图 ──────────────────────────────────
//
// 自定义背景图最大的问题是**可读性**：用户选一张花哨/深色的图，白卡和深色文字
// 压在上面会糊成一团（这正是很多"支持背景图"的 App 做不好的地方）。
// 解法是铺一层可调透明度的**米黄遮罩**（与 Design 的暖底同色系），既保留背景图的
// 氛围感，又把对比度拉回可读区间。默认 0.78（较强）—— 宁可图淡一点也别看不清字。
//
// 存储：图片**复制到应用私有目录**（不是记录 URI）。理由：content:// 授权在
// 重启/清理后可能失效，用户会遇到"背景图没了"，而私有目录的文件始终可读。
package com.wb2hub.app.ui;

import android.content.Context;
import android.content.SharedPreferences;
import android.graphics.Bitmap;
import android.graphics.BitmapFactory;
import android.graphics.drawable.BitmapDrawable;
import android.graphics.drawable.Drawable;
import android.graphics.drawable.LayerDrawable;
import android.graphics.drawable.GradientDrawable;
import android.net.Uri;
import android.view.View;

import java.io.File;
import java.io.FileOutputStream;
import java.io.InputStream;

public final class Appearance {
    private Appearance() {}

    public static final String PREFS = "wb2hub_appearance";
    private static final String KEY_IMAGE = "bg_image";     // 私有目录下的文件名
    private static final String KEY_DIM = "bg_dim";         // 遮罩不透明度 0..1
    public static final float DEFAULT_DIM = 0.78f;

    /** bgFile 背景图落盘位置（应用私有目录，随应用卸载清除）。 */
    public static File bgFile(Context c) {
        return new File(c.getFilesDir(), "bg_custom.img");
    }

    public static SharedPreferences prefs(Context c) {
        return c.getSharedPreferences(PREFS, Context.MODE_PRIVATE);
    }

    /** hasCustomBg 当前是否设置了自定义背景。 */
    public static boolean hasCustomBg(Context c) {
        String name = prefs(c).getString(KEY_IMAGE, "");
        return !name.isEmpty() && bgFile(c).exists();
    }

    /** dim 遮罩不透明度（0..1）。 */
    public static float dim(Context c) {
        return prefs(c).getFloat(KEY_DIM, DEFAULT_DIM);
    }

    public static void setDim(Context c, float v) {
        prefs(c).edit().putFloat(KEY_DIM, Math.max(0f, Math.min(1f, v))).apply();
    }

    /**
     * saveFromUri 把用户选的图片复制进私有目录并记录。
     *
     * @return 成功返回 true；失败（读不到/写不进）返回 false，调用方据以提示。
     */
    public static boolean saveFromUri(Context c, Uri uri) {
        try (InputStream in = c.getContentResolver().openInputStream(uri)) {
            if (in == null) return false;
            File f = bgFile(c);
            try (FileOutputStream out = new FileOutputStream(f)) {
                byte[] buf = new byte[8192];
                int n;
                while ((n = in.read(buf)) > 0) out.write(buf, 0, n);
            }
            prefs(c).edit().putString(KEY_IMAGE, f.getName()).apply();
            return true;
        } catch (Throwable t) {
            return false;
        }
    }

    /** clear 清除自定义背景（同时删文件，不留垃圾）。 */
    public static void clear(Context c) {
        prefs(c).edit().remove(KEY_IMAGE).apply();
        File f = bgFile(c);
        if (f.exists()) f.delete();
    }

    /**
     * applyTo 把「背景图 + 遮罩」铺到根视图上。
     *
     * 结构：LayerDrawable[ 图片, 遮罩 ]。遮罩用 Design 的暖底色（BG_MID）带 alpha，
     * 这样即便图片是冷色/深色，整体色调仍与设计系统一致（不会"看着像另一个 App"）。
     * 无自定义图时回落 Ui.pageBackground()（原渐变），保证零回归。
     */
    public static void applyTo(View root, Context c) {
        if (!hasCustomBg(c)) {
            root.setBackground(Ui.pageBackground());
            return;
        }
        Bitmap bmp = decodeScaled(c);
        if (bmp == null) {
            root.setBackground(Ui.pageBackground());
            return;
        }
        Drawable img = new BitmapDrawable(c.getResources(), bmp);
        int dimColor = Design.alpha(Design.BG_MID(), dim(c));
        GradientDrawable mask = new GradientDrawable();
        mask.setColor(dimColor);
        root.setBackground(new LayerDrawable(new Drawable[]{img, mask}));
    }

    /**
     * decodeScaled 解码背景图并按屏幕尺寸降采样。
     *
     * ★ 为什么必须降采样：用户照片动辄 4000×3000，直接解码成 Bitmap 是 ~48MB，
     * 一张背景图就能吃掉大半堆内存（低端机上直接 OOM）。这里先读 bounds 算
     * inSampleSize，压到屏幕量级（约 1080×2400 以内），内存降到 ~10MB。
     */
    private static Bitmap decodeScaled(Context c) {
        try {
            BitmapFactory.Options o = new BitmapFactory.Options();
            o.inJustDecodeBounds = true;
            BitmapFactory.decodeFile(bgFile(c).getAbsolutePath(), o);
            if (o.outWidth <= 0 || o.outHeight <= 0) return null;

            int reqW = c.getResources().getDisplayMetrics().widthPixels;
            int reqH = c.getResources().getDisplayMetrics().heightPixels;
            int sample = 1;
            while ((o.outWidth / sample) > reqW * 2 || (o.outHeight / sample) > reqH * 2) {
                sample *= 2;
            }
            BitmapFactory.Options d = new BitmapFactory.Options();
            d.inSampleSize = sample;
            d.inPreferredConfig = Bitmap.Config.RGB_565; // 背景图不需 alpha/高色深
            return BitmapFactory.decodeFile(bgFile(c).getAbsolutePath(), d);
        } catch (Throwable t) {
            return null;
        }
    }
}