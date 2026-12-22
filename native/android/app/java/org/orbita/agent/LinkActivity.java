package org.orbita.agent;

import android.app.Activity;
import android.content.Intent;
import android.net.Uri;
import android.os.Bundle;

/**
 * Takes a link from the browser and hands it to the screen. Were the screen
 * opened by the link itself, Android would repeat the link on later starts.
 */
public final class LinkActivity extends Activity {
    @Override
    protected void onCreate(Bundle saved) {
        super.onCreate(saved);
        Uri u = getIntent().getData();
        String link = u != null && u.isHierarchical() ? u.getQueryParameter("u") : null;
        MainActivity.pending = link == null ? "" : link;
        startActivity(new Intent(this, MainActivity.class).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK));
        finish();
    }
}
