package org.julianfamily.keepassgo;

import android.app.Activity;
import android.content.Context;
import android.content.Intent;

public final class AndroidFillingSettingsBridge {
    private AndroidFillingSettingsBridge() {
    }

    public static void open(Context context) {
        Intent intent = new Intent(context, KeePassGOAndroidFillingSettingsActivity.class);
        if (!(context instanceof Activity)) {
            intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
        }
        context.startActivity(intent);
    }
}
