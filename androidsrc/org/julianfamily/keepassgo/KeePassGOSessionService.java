package org.julianfamily.keepassgo;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.content.pm.ServiceInfo;
import android.os.Build;
import android.os.Handler;
import android.os.IBinder;
import android.os.Looper;
import android.os.SystemClock;

public final class KeePassGOSessionService extends Service {
    static final String ACTION_START = "org.julianfamily.keepassgo.session.START";
    static final String ACTION_NOTE_ACTIVITY = "org.julianfamily.keepassgo.session.NOTE_ACTIVITY";
    static final String ACTION_LOCK = "org.julianfamily.keepassgo.session.LOCK";
    static final String ACTION_SET_LOCKED = "org.julianfamily.keepassgo.session.SET_LOCKED";
    static final String ACTION_SET_UNLOCKED = "org.julianfamily.keepassgo.session.SET_UNLOCKED";
    static final String ACTION_REFRESH_NOTIFICATION = "org.julianfamily.keepassgo.session.REFRESH_NOTIFICATION";

    private static final int NOTIFICATION_ID = 4027;
    private static final String CHANNEL_ID = "keepassgo-vault-session";

    private final Handler handler = new Handler(Looper.getMainLooper());
    private final MobileSessionTimeoutState timeoutState = new MobileSessionTimeoutState();
    private final Runnable timeout = this::lockNow;
    private boolean locked;

    @Override
    public void onCreate() {
        super.onCreate();
        createNotificationChannel();
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startID) {
        String action = intent == null ? ACTION_START : intent.getAction();
        long now = SystemClock.elapsedRealtime();
        if (ACTION_LOCK.equals(action)) {
            lockNow();
        } else if (ACTION_REFRESH_NOTIFICATION.equals(action)) {
            showNotification();
        } else if (ACTION_SET_LOCKED.equals(action)) {
            locked = true;
            timeoutState.setLocked(true, now);
            cancelTimeout();
            showNotification();
        } else if (ACTION_SET_UNLOCKED.equals(action) || ACTION_START.equals(action)) {
            locked = false;
            timeoutState.start(now);
            showNotification();
            scheduleTimeout(now);
        } else if (ACTION_NOTE_ACTIVITY.equals(action) && !locked) {
            timeoutState.noteActivity(now);
            scheduleTimeout(now);
        }
        return START_NOT_STICKY;
    }

    @Override
    public void onDestroy() {
        cancelTimeout();
        super.onDestroy();
    }

    @Override
    public IBinder onBind(Intent intent) {
        return null;
    }

    private void scheduleTimeout(long now) {
        cancelTimeout();
        handler.postDelayed(timeout, timeoutState.remainingMillis(now));
    }

    private void cancelTimeout() {
        handler.removeCallbacks(timeout);
    }

    private void lockNow() {
        if (locked) {
            return;
        }
        locked = true;
        timeoutState.setLocked(true, SystemClock.elapsedRealtime());
        cancelTimeout();
        MobileSessionBridge.markLockRequested(this);
        showNotification();
    }

    private void createNotificationChannel() {
        NotificationChannel channel = new NotificationChannel(
                CHANNEL_ID,
                "Unlocked vault session",
                NotificationManager.IMPORTANCE_LOW
        );
        channel.setDescription("KeePassGO auto-lock status while a vault session is open");
        NotificationManager manager = (NotificationManager) getSystemService(Context.NOTIFICATION_SERVICE);
        manager.createNotificationChannel(channel);
    }

    private void showNotification() {
        Notification notification = buildNotification();
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
            startForeground(NOTIFICATION_ID, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE);
            return;
        }
        startForeground(NOTIFICATION_ID, notification);
    }

    private Notification buildNotification() {
        Intent launch = getPackageManager().getLaunchIntentForPackage(getPackageName());
        PendingIntent contentIntent = launch == null ? null : PendingIntent.getActivity(
                this,
                0,
                launch,
                PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE
        );
        Notification.Builder builder = new Notification.Builder(this, CHANNEL_ID)
                .setSmallIcon(android.R.drawable.ic_lock_lock)
                .setContentTitle(locked ? "KeePassGO vault locked" : "KeePassGO vault unlocked")
                .setContentText(locked ? "Quick Unlock is ready" : "Locks after 5 minutes of inactivity")
                .setOngoing(true)
                .setOnlyAlertOnce(true)
                .setCategory(Notification.CATEGORY_SERVICE)
                .setVisibility(Notification.VISIBILITY_PRIVATE);
        if (contentIntent != null) {
            builder.setContentIntent(contentIntent);
        }
        if (!locked) {
            Intent lockIntent = new Intent(this, KeePassGOSessionService.class);
            lockIntent.setAction(ACTION_LOCK);
            PendingIntent lockAction = PendingIntent.getService(
                    this,
                    1,
                    lockIntent,
                    PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE
            );
            builder.addAction(new Notification.Action.Builder(android.R.drawable.ic_lock_lock, "Lock now", lockAction).build());
        }
        return builder.build();
    }
}
