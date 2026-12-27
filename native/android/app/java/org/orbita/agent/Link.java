package org.orbita.agent;

import android.app.ActivityManager;
import android.content.Context;
import android.content.SharedPreferences;
import android.net.Uri;
import android.os.Build;
import android.provider.Settings;
import android.util.Base64;

import java.io.File;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;
import java.util.UUID;

/**
 * What the panel tells the phone, as one address:
 * https://MAIN/connect#1.KEY.NAME.CPU.MIB.FLAGS.PORT
 * NAME is base64url; CPU and MIB are numbers or "max"; FLAGS: s shared token,
 * c code, h hosting. The same is written by connectLink in web/app.js.
 */
final class Link {
    String server, key, name, cpu, mib;
    boolean shared, code, hosting;
    int port;

    static Link parse(String text) {
        Uri u = Uri.parse(text.trim());
        String host = u.getHost(), f = u.getEncodedFragment();
        if (host == null || host.isEmpty() || f == null || u.getUserInfo() != null || !"/connect".equals(u.getPath())) throw bad();
        boolean local = host.equals("127.0.0.1") || host.equals("localhost");
        if (!"https".equals(u.getScheme()) && !("http".equals(u.getScheme()) && local)) throw bad();
        String[] p = f.split("\\.", -1);
        if (p.length != 7 || !p[0].equals("1")) throw bad();
        Link l = new Link();
        l.server = u.getScheme() + "://" + u.getEncodedAuthority();
        l.key = p[1];
        try {
            l.name = new String(Base64.decode(p[2], Base64.URL_SAFE | Base64.NO_PADDING), StandardCharsets.UTF_8);
        } catch (IllegalArgumentException e) {
            throw bad();
        }
        l.cpu = p[3];
        l.mib = p[4];
        l.shared = p[5].contains("s");
        l.code = p[5].contains("c");
        l.hosting = p[5].contains("h");
        if (!l.key.matches("[A-Za-z0-9_-]{32,256}") || !l.name.matches("[\\p{L}0-9._-]{1,64}")
                || !l.cpu.matches("max|[1-9][0-9]{0,3}") || !l.mib.matches("max|[1-9][0-9]{2,7}") || !p[6].matches("[0-9]{0,5}")) throw bad();
        l.port = p[6].isEmpty() ? 0 : Integer.parseInt(p[6]);
        if (l.port > 65535) throw bad();
        // With a shared token every phone names itself.
        if (l.shared) l.name = ownName();
        return l;
    }

    private static IllegalArgumentException bad() {
        return new IllegalArgumentException(Texts.t("Это не ссылка подключения. Скопируйте её целиком в панели Орбиты."));
    }

    private static String ownName() {
        String model = Build.MODEL.replaceAll("[^\\p{L}0-9._-]+", "-").replaceAll("^-+|-+$", "");
        if (model.isEmpty()) model = "android";
        return model.substring(0, Math.min(40, model.length())) + "-" + UUID.randomUUID().toString().substring(0, 5);
    }

    static SharedPreferences prefs(Context c) {
        return c.getSharedPreferences("agent", Context.MODE_PRIVATE);
    }

    static Link load(Context c) {
        SharedPreferences p = prefs(c);
        if (!p.contains("key")) return null;
        Link l = new Link();
        l.server = p.getString("server", "");
        l.key = p.getString("key", "");
        l.name = p.getString("name", "");
        l.cpu = p.getString("cpu", "max");
        l.mib = p.getString("mib", "1024");
        l.shared = p.getBoolean("shared", false);
        l.code = p.getBoolean("code", false);
        l.hosting = p.getBoolean("hosting", false);
        l.port = p.getInt("port", 0);
        return l;
    }

    void save(Context c) {
        // Opening the link of the same shared token again keeps the name:
        // Main has already tied it to the token.
        Link old = load(c);
        if (shared && old != null && old.shared && old.key.equals(key) && old.server.equals(server)) name = old.name;
        prefs(c).edit().putString("server", server).putString("key", key).putString("name", name).putString("cpu", cpu).putString("mib", mib)
                .putBoolean("shared", shared).putBoolean("code", code).putBoolean("hosting", hosting).putInt("port", port).apply();
    }

    static void forget(Context c) {
        prefs(c).edit().remove("server").remove("key").remove("name").putBoolean("on", false).apply();
    }

    String allowed() {
        List<String> a = new ArrayList<>();
        if (code) a.add(Texts.t("запускать программы и скрипты"));
        if (hosting) a.add(Texts.t("размещать сайты"));
        return a.isEmpty() ? Texts.t("только встроенные расчёты и модули WebAssembly") : String.join(", ", a);
    }

    String limits() {
        return (cpu.equals("max") ? Texts.t("все процессоры") : Texts.t("процессоров:") + " " + cpu) + ", "
                + (mib.equals("max") ? Texts.t("вся память, кроме запаса") : String.format(Locale.ROOT, Texts.t("память %s МиБ"), mib));
    }

    /** The command line of the agent; the key goes through the environment. */
    List<String> command(Context c, File agent) {
        // The agent refuses to offer more than the phone has.
        String cores = cpu.equals("max") ? cpu : "" + Math.min(Integer.parseInt(cpu), Runtime.getRuntime().availableProcessors());
        ActivityManager.MemoryInfo m = new ActivityManager.MemoryInfo();
        c.getSystemService(ActivityManager.class).getMemoryInfo(m);
        String memory = mib.equals("max") ? mib : "" + Math.max(128, Math.min(Long.parseLong(mib), (m.totalMem >> 20) * 9 / 10));
        List<String> a = new ArrayList<>(List.of(agent.getPath(), "worker", "-server", server, "-name", name, "-cpu", cores, "-memory-mib", memory,
                "-work-dir", new File(c.getFilesDir(), "work").getPath()));
        String id = Settings.Secure.getString(c.getContentResolver(), Settings.Secure.ANDROID_ID);
        if (id != null && !id.isEmpty()) {
            a.add("-hwid");
            a.add(id);
        }
        if (code) a.add("-allow-code");
        if (hosting) a.add("-allow-hosting");
        if (hosting && port > 0) {
            a.add("-host-listen");
            a.add(":" + port);
        }
        return a;
    }
}
