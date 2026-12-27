package org.orbita.agent;

import android.annotation.SuppressLint;
import android.app.Activity;
import android.app.AlertDialog;
import android.content.Intent;
import android.content.res.ColorStateList;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.net.Uri;
import android.os.PowerManager;
import android.provider.Settings;
import android.view.View;
import android.view.ViewGroup;
import android.widget.Button;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

/** The only screen: connect the phone, then watch and switch the agent. */
public final class MainActivity extends Activity {
    private LinearLayout page;
    private TextView status, journal;
    private Button power;

    static String pending; // a link just opened, see LinkActivity

    @Override
    protected void onResume() {
        super.onResume();
        AgentService.listener = this::refresh;
        draw(); // the battery setting may have changed meanwhile
        String link = pending;
        pending = null;
        if (link != null) connect(link);
    }

    @Override
    protected void onPause() {
        AgentService.listener = null;
        super.onPause();
    }

    /** Any site can open such a link, so the person always confirms it. */
    private void connect(String text) {
        Link l;
        try {
            l = Link.parse(text);
        } catch (IllegalArgumentException e) {
            new AlertDialog.Builder(this).setTitle(Texts.t("Не получилось подключить")).setMessage(e.getMessage()).setPositiveButton(Texts.t("Понятно"), null).show();
            return;
        }
        Link old = Link.load(this);
        String replaced = old == null ? "" : "\n\n" + Texts.t("Прежнее подключение (") + Uri.parse(old.server).getHost() + Texts.t(") будет заменено.");
        new AlertDialog.Builder(this).setTitle(Texts.t("Подключить телефон?"))
                .setMessage(Texts.t("Кластер:") + " " + l.server + "\n" + Texts.t("Имя устройства:") + " " + l.name + "\n" + Texts.t("Отдаём:") + " " + l.limits() + "\n" + Texts.t("Разрешено:") + " " + l.allowed()
                        + "\n\n" + Texts.t("Подключайтесь только к кластеру, которому доверяете.") + replaced)
                .setNegativeButton(Texts.t("Отмена"), null)
                .setPositiveButton(Texts.t("Подключить"), (d, w) -> {
                    l.save(this);
                    AgentService.start(this);
                    draw();
                    if (!unrestricted()) askBattery();
                }).show();
    }

    private void draw() {
        page = new LinearLayout(this);
        page.setOrientation(LinearLayout.VERTICAL);
        page.setPadding(dp(20), dp(24), dp(20), dp(24));
        status = journal = null;
        power = null;
        text(Texts.t("Орбита"), 26, R.color.ink, 0).setTypeface(null, Typeface.BOLD);
        Link l = Link.load(this);
        if (l == null) drawConnect();
        else drawAgent(l);
        ScrollView s = new ScrollView(this);
        s.setFillViewport(true);
        s.addView(page);
        setContentView(s);
        refresh();
    }

    private void drawConnect() {
        text(Texts.t("Телефон ещё не подключён к кластеру."), 16, R.color.ink, 8);
        text(Texts.t("В панели Орбиты нажмите «Подключить устройство», выберите Android и отсканируйте QR-код камерой телефона. На открывшейся странице нажмите «Подключить»."), 14, R.color.muted, 8);
        text(Texts.t("Или вставьте ссылку подключения:"), 14, R.color.ink, 24);
        EditText e = new EditText(this);
        e.setHint("https://…/connect#…");
        e.setSingleLine(true);
        e.setInputType(android.text.InputType.TYPE_CLASS_TEXT | android.text.InputType.TYPE_TEXT_VARIATION_URI);
        add(e, 4);
        button(Texts.t("Подключить"), true, v -> connect(e.getText().toString()));
    }

    private void drawAgent(Link l) {
        status = text("", 16, R.color.ink, 8);
        status.setTypeface(null, Typeface.BOLD);
        text(l.name + "\n" + l.server + "\n" + Texts.t("Отдаём:") + " " + l.limits() + "\n" + Texts.t("Разрешено:") + " " + l.allowed(), 14, R.color.muted, 8);
        power = button("", true, v -> {
            if (AgentService.wanted(this)) AgentService.stop(this);
            else AgentService.start(this);
            refresh();
        });
        if (!unrestricted()) {
            text(Texts.t("Android экономит заряд и может остановить агент в фоне."), 14, R.color.warn, 20);
            button(Texts.t("Разрешить работу в фоне"), false, v -> askBattery());
        }
        text(Texts.t("Журнал"), 14, R.color.ink, 24).setTypeface(null, Typeface.BOLD);
        journal = text("", 11, R.color.muted, 8);
        journal.setTypeface(Typeface.MONOSPACE);
        journal.setTextIsSelectable(true);
        journal.setPadding(dp(12), dp(12), dp(12), dp(12));
        journal.setBackground(box(R.color.surface, true));
        button(Texts.t("Отключить от кластера"), false, v -> new AlertDialog.Builder(this).setTitle(Texts.t("Отключить телефон?"))
                .setMessage(Texts.t("Агент остановится, ключ удалится с телефона. Чтобы ключ нельзя было использовать снова, отзовите его в панели."))
                .setNegativeButton(Texts.t("Отмена"), null)
                .setPositiveButton(Texts.t("Отключить"), (d, w) -> {
                    AgentService.stop(this);
                    Link.forget(this);
                    draw();
                }).show());
    }

    private void refresh() {
        if (status == null) return;
        boolean on = AgentService.wanted(this);
        AgentService.State s = AgentService.state();
        status.setText(AgentService.text(s));
        status.setTextColor(getColor(s == AgentService.State.ONLINE ? R.color.ok : s == AgentService.State.DENIED || s == AgentService.State.FAILED ? R.color.bad
                : s == AgentService.State.OFFLINE ? R.color.warn : R.color.muted));
        power.setText(on ? Texts.t("Остановить") : Texts.t("Запустить"));
        String j = AgentService.journal();
        if (j.isEmpty()) j = Texts.t("Пока пусто");
        // Replacing the same text would drop the selection.
        if (!j.contentEquals(journal.getText())) journal.setText(j);
    }

    private boolean unrestricted() {
        return getSystemService(PowerManager.class).isIgnoringBatteryOptimizations(getPackageName());
    }

    @SuppressLint("BatteryLife") // the agent's whole purpose is work in the background
    private void askBattery() {
        try {
            startActivity(new Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, Uri.parse("package:" + getPackageName())));
        } catch (android.content.ActivityNotFoundException e) {
            startActivity(new Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.parse("package:" + getPackageName())));
        }
    }

    private int dp(int v) {
        return Math.round(v * getResources().getDisplayMetrics().density);
    }

    private void add(View v, int top) {
        LinearLayout.LayoutParams p = new LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        p.topMargin = dp(top);
        page.addView(v, p);
    }

    private TextView text(String s, int size, int color, int top) {
        TextView t = new TextView(this);
        t.setText(s);
        t.setTextSize(size);
        t.setTextColor(getColor(color));
        t.setLineSpacing(0, 1.2f);
        add(t, top);
        return t;
    }

    private GradientDrawable box(int fill, boolean border) {
        GradientDrawable g = new GradientDrawable();
        g.setColor(getColor(fill));
        g.setCornerRadius(dp(10));
        if (border) g.setStroke(dp(1), getColor(R.color.line));
        return g;
    }

    private Button button(String s, boolean main, View.OnClickListener l) {
        Button b = new Button(this);
        b.setText(s);
        b.setAllCaps(false);
        b.setTextSize(16);
        b.setTextColor(getColor(main ? R.color.accentInk : R.color.ink));
        b.setStateListAnimator(null);
        b.setBackground(new android.graphics.drawable.RippleDrawable(ColorStateList.valueOf(0x33888888), box(main ? R.color.accent : R.color.surface, !main), null));
        b.setMinHeight(dp(48));
        b.setOnClickListener(l);
        add(b, 14);
        return b;
    }
}
