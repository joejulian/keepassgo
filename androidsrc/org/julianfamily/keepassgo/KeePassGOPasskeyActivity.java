package org.julianfamily.keepassgo;

import android.app.Activity;
import android.os.Bundle;

public final class KeePassGOPasskeyActivity extends Activity {
    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        PasskeyBridge.begin(this, getIntent());
    }
}
