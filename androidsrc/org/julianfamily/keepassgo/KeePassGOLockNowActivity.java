package org.julianfamily.keepassgo;

import android.app.Activity;
import android.content.Intent;
import android.os.Bundle;

public final class KeePassGOLockNowActivity extends Activity {
    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        MobileSessionBridge.markLockRequested(this);
        Intent intent = new Intent(this, KeePassGOSessionService.class);
        intent.setAction(KeePassGOSessionService.ACTION_SET_LOCKED);
        startService(intent);
        finish();
    }
}
