package org.orbita.agent;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.content.IntentFilter;
import android.net.ConnectivityManager;
import android.net.LinkProperties;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.wifi.WifiManager;
import android.os.BatteryManager;
import android.os.Handler;
import android.os.IBinder;
import android.os.Looper;
import android.os.PowerManager;

import java.io.BufferedReader;
import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.net.InetAddress;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.util.ArrayDeque;
import java.util.Map;
import java.util.concurrent.TimeUnit;

/** Keeps the agent, a separate program inside the app, running. */
public final class AgentService extends Service {
    enum State { OFF, STARTING, ONLINE, OFFLINE, DENIED, FAILED }

    private static final int NOTE = 1;
    private static final int LINES = 200;
    private static final Handler ui = new Handler(Looper.getMainLooper());
    private static final ArrayDeque<String> log = new ArrayDeque<>();
    private static State state = State.OFF;
    static Runnable listener; // the open screen; main thread only

    private final Object lock = new Object();
    private Thread loop;
    private Process process;
    private boolean stopping, again;
    private PowerManager.WakeLock awake;
    private Handler senses;
    private WifiManager.WifiLock wifi;
    private ConnectivityManager.NetworkCallback network;

    static boolean wanted(Context c) {
        return Link.prefs(c).getBoolean("on", false) && Link.load(c) != null;
    }

    /** Starts the agent; a running one starts again with the saved settings. */
    static void start(Context c) {
        Link.prefs(c).edit().putBoolean("on", true).apply();
        c.startForegroundService(new Intent(c, AgentService.class));
    }

    static void stop(Context c) {
        Link.prefs(c).edit().putBoolean("on", false).apply();
        c.stopService(new Intent(c, AgentService.class));
    }

    static State state() {
        synchronized (log) {
            return state;
        }
    }

    static String journal() {
        synchronized (log) {
            return String.join("\n", log);
        }
    }

    @Override
    public IBinder onBind(Intent i) {
        return null;
    }

    @Override
    public void onCreate() {
        NotificationChannel ch = new NotificationChannel("agent", Texts.t("Работа агента"), NotificationManager.IMPORTANCE_LOW);
        ch.setShowBadge(false);
        getSystemService(NotificationManager.class).createNotificationChannel(ch);
        awake = getSystemService(PowerManager.class).newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "orbita:agent");
        awake.acquire();
        wifi = getApplicationContext().getSystemService(WifiManager.class).createWifiLock(WifiManager.WIFI_MODE_FULL_HIGH_PERF, "orbita:agent");
        wifi.acquire();
        network = new ConnectivityManager.NetworkCallback() {
            @Override
            public void onLinkPropertiesChanged(Network n, LinkProperties p) {
                writeResolvers(p);
                if (senses != null) senses.post(AgentService.this::writeSenses);
            }

            @Override
            public void onLost(Network n) {
                if (senses != null) senses.post(AgentService.this::writeSenses);
            }
        };
        getSystemService(ConnectivityManager.class).registerDefaultNetworkCallback(network);
        senses = new Handler(Looper.getMainLooper());
        senses.post(this::writeSenses);
    }

    /**
     * The agent may not ask the system about the battery and the network, so
     * the rules of the owner ("only while charging", "only over Wi-Fi") read
     * this file.
     */
    private void writeSenses() {
        Intent battery = registerReceiver(null, new IntentFilter(Intent.ACTION_BATTERY_CHANGED));
        ConnectivityManager cm = getSystemService(ConnectivityManager.class);
        NetworkCapabilities net = cm.getNetworkCapabilities(cm.getActiveNetwork());
        StringBuilder s = new StringBuilder("{\"At\":").append(System.currentTimeMillis() / 1000);
        if (battery != null) {
            s.append(",\"Charging\":").append(battery.getIntExtra(BatteryManager.EXTRA_PLUGGED, 0) != 0);
            s.append(",\"Temp\":").append(battery.getIntExtra(BatteryManager.EXTRA_TEMPERATURE, 0) / 10.0);
        }
        s.append(",\"WiFi\":").append(net != null && (net.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) || net.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET))).append('}');
        File home = new File(getFilesDir(), "home");
        home.mkdirs();
        File next = new File(home, "device.json.new");
        try (OutputStream out = new FileOutputStream(next)) {
            out.write(s.toString().getBytes(StandardCharsets.UTF_8));
            next.renameTo(new File(home, "device.json"));
        } catch (IOException e) {
            // The agent treats an old file as unknown.
        }
        senses.removeCallbacksAndMessages(null);
        if (!stopping) senses.postDelayed(this::writeSenses, 15000);
    }

    @Override
    public int onStartCommand(Intent i, int flags, int id) {
        startForeground(NOTE, note(state()));
        if (!wanted(this)) {
            stopSelf();
            return START_NOT_STICKY;
        }
        synchronized (lock) {
            if (loop == null) {
                loop = new Thread(this::keepRunning, "agent");
                loop.start();
            } else {
                again = true;
                if (process != null) process.destroy();
                lock.notifyAll();
            }
        }
        return START_STICKY;
    }

    @Override
    public void onDestroy() {
        synchronized (lock) {
            stopping = true;
            if (process != null) process.destroy();
            lock.notifyAll();
        }
        getSystemService(ConnectivityManager.class).unregisterNetworkCallback(network);
        senses.removeCallbacksAndMessages(null);
        wifi.release();
        awake.release();
        set(State.OFF);
    }

    private void keepRunning() {
        long pause = 5;
        while (true) {
            long began = System.nanoTime();
            synchronized (lock) {
                if (stopping) return;
                again = false;
            }
            set(State.STARTING);
            try {
                runOnce();
            } catch (IOException e) {
                add(Texts.t("Не удалось запустить агент:") + " " + e.getMessage());
            }
            synchronized (lock) {
                process = null;
                if (stopping) return;
                if (again) continue;
                boolean denied = state() == State.DENIED;
                if (!denied) set(State.FAILED);
                pause = System.nanoTime() - began > TimeUnit.MINUTES.toNanos(1) ? 5 : Math.min(pause * 2, 300);
                long until = System.nanoTime() + TimeUnit.SECONDS.toNanos(denied ? 300 : pause);
                try {
                    for (long left; !stopping && !again && (left = until - System.nanoTime()) > 0; ) lock.wait(left / 1_000_000 + 1);
                } catch (InterruptedException e) {
                    return;
                }
            }
        }
    }

    private void runOnce() throws IOException {
        Link link = Link.load(this);
        if (link == null) return;
        File home = new File(getFilesDir(), "home");
        home.mkdirs();
        ConnectivityManager cm = getSystemService(ConnectivityManager.class);
        LinkProperties lp = cm.getLinkProperties(cm.getActiveNetwork());
        if (lp != null) writeResolvers(lp);
        ProcessBuilder b = new ProcessBuilder(link.command(this, program())).directory(home).redirectErrorStream(true);
        Map<String, String> env = b.environment();
        env.put("CLUSTER_WORKER_TOKEN", link.key);
        env.put("HOME", home.getPath());
        env.put("TMPDIR", getCacheDir().getPath());
        env.put("ORBITA_LANG", Texts.lang());
        env.put("PREFIX", prefix().getPath());
        Process p;
        synchronized (lock) {
            if (stopping || again) return;
            p = process = b.start();
        }
        p.getOutputStream().close();
        try (BufferedReader r = new BufferedReader(new InputStreamReader(p.getInputStream(), StandardCharsets.UTF_8))) {
            for (String line; (line = r.readLine()) != null; ) {
                add(line);
                String text = line.replaceFirst("^\\d{4}/\\d\\d/\\d\\d \\d\\d:\\d\\d:\\d\\d ", "");
                if (text.equals("connected")) set(State.ONLINE);
                else if (text.startsWith(Texts.t("доступ запрещён"))) set(State.DENIED);
                // After a restart Main keeps the name for the old session a while.
                else if (text.contains(Texts.t("Имя устройства уже занято"))) set(State.STARTING);
                else if (text.startsWith("Post ") || text.startsWith("poll: ")) set(State.OFFLINE);
            }
        } catch (IOException e) {
            // The stream closes under the reader when the agent is stopped.
        }
        try {
            add(Texts.t("Агент завершился, код") + " " + p.waitFor());
        } catch (InterruptedException e) {
            p.destroy();
        }
    }

    /**
     * The agent in the data folder, where it can replace itself with the build
     * Main serves. A new version of the app brings its own copy.
     */
    private File program() throws IOException {
        File agent = new File(getFilesDir(), "agent");
        long installed;
        try {
            installed = getPackageManager().getPackageInfo(getPackageName(), 0).lastUpdateTime;
        } catch (Exception e) {
            throw new IOException(e);
        }
        if (agent.exists() && Link.prefs(this).getLong("agentFrom", 0) == installed) return agent;
        File next = new File(getFilesDir(), "agent.next");
        try (InputStream in = Files.newInputStream(new File(getApplicationInfo().nativeLibraryDir, "liborbita.so").toPath());
             OutputStream out = new FileOutputStream(next)) {
            byte[] buf = new byte[1 << 16];
            for (int n; (n = in.read(buf)) > 0; ) out.write(buf, 0, n);
        }
        if (!next.setExecutable(true, true) || !next.renameTo(agent)) throw new IOException(Texts.t("нет доступа к папке приложения"));
        Link.prefs(this).edit().putLong("agentFrom", installed).apply();
        return agent;
    }

    private File prefix() {
        return new File(getFilesDir(), "usr");
    }

    /** Android has no resolv.conf; the agent reads this one, as in Termux. */
    private void writeResolvers(LinkProperties p) {
        StringBuilder s = new StringBuilder();
        for (InetAddress a : p.getDnsServers()) s.append("nameserver ").append(a.getHostAddress()).append('\n');
        File etc = new File(prefix(), "etc");
        etc.mkdirs();
        synchronized (lock) {
            File next = new File(etc, "resolv.conf.new");
            try (OutputStream out = new FileOutputStream(next)) {
                out.write(s.toString().getBytes(StandardCharsets.UTF_8));
            } catch (IOException e) {
                return; // public servers remain
            }
            next.renameTo(new File(etc, "resolv.conf"));
        }
    }

    private static void add(String line) {
        synchronized (log) {
            if (log.size() >= LINES) log.removeFirst();
            log.addLast(line);
        }
        changed();
    }

    private void set(State s) {
        synchronized (lock) {
            if (stopping) s = State.OFF; // late lines of a stopped agent
            synchronized (log) {
                if (state == s) return;
                state = s;
            }
            if (!stopping) getSystemService(NotificationManager.class).notify(NOTE, note(s));
        }
        changed();
    }

    private static void changed() {
        ui.post(() -> {
            if (listener != null) listener.run();
        });
    }

    static String text(State s) {
        switch (s) {
            case ONLINE: return Texts.t("Подключено к кластеру");
            case OFFLINE: return Texts.t("Нет связи с Main, пробуем снова");
            case FAILED: return Texts.t("Агент остановился, скоро запустим снова");
            case DENIED: return Texts.t("Main отклонил ключ: возможно, он отозван");
            case STARTING: return Texts.t("Подключаемся…");
            default: return Texts.t("Агент выключен");
        }
    }

    private Notification note(State s) {
        return new Notification.Builder(this, "agent").setSmallIcon(R.drawable.notify).setContentTitle(text(s)).setOngoing(true).setShowWhen(false)
                .setContentIntent(PendingIntent.getActivity(this, 0, new Intent(this, MainActivity.class), PendingIntent.FLAG_IMMUTABLE)).build();
    }
}
