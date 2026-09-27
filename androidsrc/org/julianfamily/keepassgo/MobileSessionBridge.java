package org.julianfamily.keepassgo;

import android.Manifest;
import android.app.Activity;
import android.app.ActivityManager;
import android.app.KeyguardManager;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.hardware.biometrics.BiometricManager;
import android.hardware.biometrics.BiometricPrompt;
import android.hardware.fingerprint.FingerprintManager;
import android.os.Build;
import android.os.CancellationSignal;
import android.security.keystore.KeyGenParameterSpec;
import android.security.keystore.KeyPermanentlyInvalidatedException;
import android.security.keystore.KeyProperties;

import java.lang.ref.WeakReference;
import java.nio.charset.StandardCharsets;
import java.security.KeyPair;
import java.security.KeyPairGenerator;
import java.security.KeyStore;
import java.security.PrivateKey;
import java.security.spec.MGF1ParameterSpec;
import java.util.ArrayDeque;
import java.util.concurrent.atomic.AtomicBoolean;

import javax.crypto.Cipher;
import javax.crypto.spec.OAEPParameterSpec;
import javax.crypto.spec.PSource;

public final class MobileSessionBridge {
    private static final String KEY_ALIAS = "keepassgo-mobile-session-biometric-v1";
    private static final String TRANSFORMATION = "RSA/ECB/OAEPWithSHA-256AndMGF1Padding";
    // Android providers otherwise disagree on the implicit MGF1 digest. SHA-1
    // is used only for OAEP's mask function; the message digest remains SHA-256.
    private static final OAEPParameterSpec OAEP_PARAMETERS = new OAEPParameterSpec(
            "SHA-256", "MGF1", MGF1ParameterSpec.SHA1, PSource.PSpecified.DEFAULT);
    private static final String PREFERENCES = "keepassgo-mobile-session";
    private static final String NOTIFICATION_PERMISSION_REQUESTED = "notification-permission-requested";
    private static final AtomicBoolean LOCK_REQUESTED = new AtomicBoolean(false);
    private static final AtomicBoolean ACTIVITY_REQUESTED = new AtomicBoolean(false);
    private static final ArrayDeque<String> AUTOFILL_ASSOCIATIONS = new ArrayDeque<>();
    private static WeakReference<KeePassGOAutofillPickerActivity> pendingAutofillPicker =
            new WeakReference<>(null);
    private static WeakReference<KeePassGOAutofillPickerActivity> pendingAutofillUnlockPicker =
            new WeakReference<>(null);

    private static byte[] wrappedToken;
    private static String biometricToken = "";
    private static String biometricError = "";
    private static boolean biometricPending;

    private MobileSessionBridge() {
    }

    static void requestFrame() {
        nativeRequestFrame();
    }

    public static synchronized void startSession(Context context, String token) {
        clearBiometricResult();
        LOCK_REQUESTED.set(false);
        ACTIVITY_REQUESTED.set(false);
        try {
            KeyPair keyPair = getOrCreateKeyPair();
            Cipher cipher = Cipher.getInstance(TRANSFORMATION);
            cipher.init(Cipher.ENCRYPT_MODE, keyPair.getPublic(), OAEP_PARAMETERS);
            wrappedToken = cipher.doFinal(token.getBytes(StandardCharsets.UTF_8));
        } catch (Exception err) {
            wrappedToken = null;
            biometricError = "Biometric quick unlock could not be prepared.";
        }

        requestNotificationPermission(context);
        Intent intent = new Intent(context, KeePassGOSessionService.class);
        intent.setAction(KeePassGOSessionService.ACTION_START);
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            context.startForegroundService(intent);
        } else {
            context.startService(intent);
        }
    }

    public static void noteActivity(Context context) {
        ACTIVITY_REQUESTED.set(true);
        Intent intent = new Intent(context, KeePassGOSessionService.class);
        intent.setAction(KeePassGOSessionService.ACTION_NOTE_ACTIVITY);
        context.startService(intent);
        nativeRequestFrame();
    }

    public static boolean consumeLockRequest() {
        return LOCK_REQUESTED.getAndSet(false);
    }

    public static boolean consumeActivityRequest() {
        return ACTIVITY_REQUESTED.getAndSet(false);
    }

    static synchronized boolean requestAutofillUnlock(KeePassGOAutofillPickerActivity picker) {
        Intent launchIntent = picker.getPackageManager().getLaunchIntentForPackage(picker.getPackageName());
        if (launchIntent == null
                || pendingAutofillPicker.get() != null
                || pendingAutofillUnlockPicker.get() != null) {
            return false;
        }
        launchIntent.addFlags(
                Intent.FLAG_ACTIVITY_NEW_TASK
                        | Intent.FLAG_ACTIVITY_REORDER_TO_FRONT
                        | Intent.FLAG_ACTIVITY_NO_ANIMATION
        );
        pendingAutofillUnlockPicker = new WeakReference<>(picker);
        try {
            picker.startActivity(launchIntent);
        } catch (RuntimeException err) {
            pendingAutofillUnlockPicker.clear();
            return false;
        }
        nativeRequestFrame();
        return true;
    }

    static synchronized void cancelAutofillUnlock(KeePassGOAutofillPickerActivity picker) {
        if (pendingAutofillUnlockPicker.get() == picker) {
            pendingAutofillUnlockPicker.clear();
        }
    }

    public static synchronized void completeAutofillUnlock(Context context) {
        AutofillCacheStore.finishUnlock(context);
        KeePassGOAutofillPickerActivity picker = pendingAutofillUnlockPicker.get();
        pendingAutofillUnlockPicker.clear();
        if (picker == null || picker.isFinishing()) {
            return;
        }
        picker.runOnUiThread(() -> {
            movePickerTaskToFront(context, picker);
            picker.resumeAfterUnlock();
        });
    }

    static synchronized boolean requestAutofillAssociation(
            KeePassGOAutofillPickerActivity picker,
            String entryID,
            String target
    ) {
        String request;
        try {
            request = AndroidAppAssociationRequest.encode(entryID, target);
        } catch (IllegalArgumentException err) {
            return false;
        }

        Intent launchIntent = picker.getPackageManager().getLaunchIntentForPackage(picker.getPackageName());
        if (launchIntent == null || pendingAutofillPicker.get() != null) {
            return false;
        }
        launchIntent.addFlags(
                Intent.FLAG_ACTIVITY_NEW_TASK
                        | Intent.FLAG_ACTIVITY_REORDER_TO_FRONT
                        | Intent.FLAG_ACTIVITY_NO_ANIMATION
        );
        AUTOFILL_ASSOCIATIONS.addLast(request);
        pendingAutofillPicker = new WeakReference<>(picker);
        try {
            picker.startActivity(launchIntent);
        } catch (RuntimeException err) {
            AUTOFILL_ASSOCIATIONS.removeLastOccurrence(request);
            pendingAutofillPicker.clear();
            return false;
        }
        nativeRequestFrame();
        return true;
    }

    public static synchronized String consumeAutofillAssociation() {
        String request = AUTOFILL_ASSOCIATIONS.pollFirst();
        return request == null ? "" : request;
    }

    public static synchronized void completeAutofillAssociation(Context context, String message) {
        KeePassGOAutofillPickerActivity picker = pendingAutofillPicker.get();
        pendingAutofillPicker.clear();
        if (picker == null || picker.isFinishing()) {
            return;
        }
        picker.runOnUiThread(() -> {
            movePickerTaskToFront(context, picker);
            picker.completePendingAndroidAppAssociation(message);
        });
    }

    private static void movePickerTaskToFront(
            Context context,
            KeePassGOAutofillPickerActivity picker
    ) {
        ActivityManager manager = (ActivityManager) context.getSystemService(Context.ACTIVITY_SERVICE);
        if (manager == null) {
            return;
        }
        try {
            manager.moveTaskToFront(picker.getTaskId(), ActivityManager.MOVE_TASK_NO_USER_ACTION);
        } catch (RuntimeException ignored) {
            // Completing the authentication result still returns Android to the
            // requesting login when task reordering is unavailable.
        }
    }

    static void markLockRequested(Context context) {
        LOCK_REQUESTED.set(true);
        ACTIVITY_REQUESTED.set(false);
        AutofillCacheStore.lock(context);
        nativeRequestFrame();
    }

    public static void setLocked(Context context, boolean locked) {
        if (locked) {
            ACTIVITY_REQUESTED.set(false);
            AutofillCacheStore.lock(context);
        }
        Intent intent = new Intent(context, KeePassGOSessionService.class);
        intent.setAction(locked ? KeePassGOSessionService.ACTION_SET_LOCKED : KeePassGOSessionService.ACTION_SET_UNLOCKED);
        context.startService(intent);
    }

    public static synchronized void stopSession(Context context) {
        AutofillCacheStore.lock(context);
        wrappedToken = null;
        clearBiometricResult();
        AUTOFILL_ASSOCIATIONS.clear();
        pendingAutofillPicker.clear();
        LOCK_REQUESTED.set(false);
        ACTIVITY_REQUESTED.set(false);
        context.stopService(new Intent(context, KeePassGOSessionService.class));
    }

    public static boolean biometricAvailable(Context context) {
        if (wrappedToken == null || Build.VERSION.SDK_INT < Build.VERSION_CODES.P) {
            return false;
        }
        KeyguardManager keyguard = (KeyguardManager) context.getSystemService(Context.KEYGUARD_SERVICE);
        if (keyguard == null || !keyguard.isDeviceSecure()) {
            return false;
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            BiometricManager manager = (BiometricManager) context.getSystemService(Context.BIOMETRIC_SERVICE);
            return manager != null && manager.canAuthenticate() == BiometricManager.BIOMETRIC_SUCCESS;
        }
        FingerprintManager manager = (FingerprintManager) context.getSystemService(Context.FINGERPRINT_SERVICE);
        return manager != null && manager.isHardwareDetected() && manager.hasEnrolledFingerprints();
    }

    public static synchronized void requestBiometricUnlock(Context context) {
        clearBiometricResult();
        if (!(context instanceof Activity)) {
            biometricPending = true;
            try {
                Intent intent = new Intent(context, KeePassGOBiometricActivity.class);
                intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_NO_ANIMATION);
                context.startActivity(intent);
            } catch (Exception err) {
                setBiometricError("Biometric quick unlock could not be started.");
            }
            return;
        }

        beginBiometricUnlock((Activity) context);
    }

    static synchronized void beginBiometricUnlock(Activity activity) {
        if (!biometricAvailable(activity)) {
            biometricError = "No enrolled biometric is available on this device.";
            biometricPending = false;
            finishBiometricActivity(activity);
            return;
        }

        try {
            KeyStore keyStore = KeyStore.getInstance("AndroidKeyStore");
            keyStore.load(null);
            PrivateKey privateKey = (PrivateKey) keyStore.getKey(KEY_ALIAS, null);
            if (privateKey == null || wrappedToken == null) {
                biometricError = "Biometric quick unlock expired. Use the full master key.";
                biometricPending = false;
                finishBiometricActivity(activity);
                return;
            }
            Cipher cipher = Cipher.getInstance(TRANSFORMATION);
            cipher.init(Cipher.DECRYPT_MODE, privateKey, OAEP_PARAMETERS);
            BiometricPrompt prompt = new BiometricPrompt.Builder(activity)
                    .setTitle("Unlock KeePassGO")
                    .setSubtitle("Confirm your identity to unlock this vault")
                    .setNegativeButton("Use master key", activity.getMainExecutor(), (dialog, which) -> {
                        setBiometricError("Biometric unlock canceled.");
                        finishBiometricActivity(activity);
                    })
                    .build();
            biometricPending = true;
            prompt.authenticate(
                    new BiometricPrompt.CryptoObject(cipher),
                    new CancellationSignal(),
                    activity.getMainExecutor(),
                    new BiometricPrompt.AuthenticationCallback() {
                        @Override
                        public void onAuthenticationSucceeded(BiometricPrompt.AuthenticationResult result) {
                            try {
                                Cipher resultCipher = result.getCryptoObject() == null ? null : result.getCryptoObject().getCipher();
                                if (resultCipher == null) {
                                    setBiometricError("Biometric quick unlock did not return a secure cipher.");
                                    return;
                                }
                                setBiometricToken(new String(resultCipher.doFinal(wrappedToken), StandardCharsets.UTF_8));
                            } catch (Exception err) {
                                setBiometricError("Biometric quick unlock expired. Use the full master key.");
                            } finally {
                                finishBiometricActivity(activity);
                            }
                        }

                        @Override
                        public void onAuthenticationError(int errorCode, CharSequence errString) {
                            setBiometricError(errString == null ? "Biometric unlock failed." : errString.toString());
                            finishBiometricActivity(activity);
                        }

                        @Override
                        public void onAuthenticationFailed() {
                            // The platform prompt allows another biometric scan. No vault
                            // key or session token is released by a failed scan.
                        }
                    }
            );
        } catch (Exception err) {
            biometricError = "Biometric quick unlock could not be started.";
            biometricPending = false;
            finishBiometricActivity(activity);
        }
    }

    private static void finishBiometricActivity(Activity activity) {
        activity.finish();
        nativeRequestFrame();
    }

    public static synchronized String consumeBiometricToken() {
        String result = biometricToken;
        biometricToken = "";
        return result;
    }

    public static synchronized String consumeBiometricError() {
        String result = biometricError;
        biometricError = "";
        return result;
    }

    public static synchronized boolean biometricPending() {
        return biometricPending;
    }

    private static synchronized void setBiometricToken(String token) {
        biometricToken = token;
        biometricError = "";
        biometricPending = false;
    }

    private static synchronized void setBiometricError(String message) {
        biometricToken = "";
        biometricError = message;
        biometricPending = false;
    }

    private static void clearBiometricResult() {
        biometricToken = "";
        biometricError = "";
        biometricPending = false;
    }

    private static KeyPair getOrCreateKeyPair() throws Exception {
        KeyStore keyStore = KeyStore.getInstance("AndroidKeyStore");
        keyStore.load(null);
        if (keyStore.containsAlias(KEY_ALIAS)) {
            PrivateKey privateKey = (PrivateKey) keyStore.getKey(KEY_ALIAS, null);
            if (privateKey != null && keyStore.getCertificate(KEY_ALIAS) != null) {
                try {
                    Cipher probe = Cipher.getInstance(TRANSFORMATION);
                    probe.init(Cipher.DECRYPT_MODE, privateKey, OAEP_PARAMETERS);
                    return new KeyPair(keyStore.getCertificate(KEY_ALIAS).getPublicKey(), privateKey);
                } catch (KeyPermanentlyInvalidatedException err) {
                    // Enrollment changes invalidate the previous private key.
                }
            }
            keyStore.deleteEntry(KEY_ALIAS);
        }

        KeyPairGenerator generator = KeyPairGenerator.getInstance(KeyProperties.KEY_ALGORITHM_RSA, "AndroidKeyStore");
        KeyGenParameterSpec.Builder builder = new KeyGenParameterSpec.Builder(KEY_ALIAS, KeyProperties.PURPOSE_DECRYPT)
                .setKeySize(2048)
                .setDigests(KeyProperties.DIGEST_SHA256, KeyProperties.DIGEST_SHA1)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_RSA_OAEP)
                .setUserAuthenticationRequired(true)
                .setInvalidatedByBiometricEnrollment(true);
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            builder.setUserAuthenticationParameters(0, KeyProperties.AUTH_BIOMETRIC_STRONG);
        } else {
            builder.setUserAuthenticationValidityDurationSeconds(-1);
        }
        generator.initialize(builder.build());
        return generator.generateKeyPair();
    }

    private static void requestNotificationPermission(Context context) {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU
                || context.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) == PackageManager.PERMISSION_GRANTED) {
            return;
        }
        if (context.getSharedPreferences(PREFERENCES, Context.MODE_PRIVATE)
                .getBoolean(NOTIFICATION_PERMISSION_REQUESTED, false)) {
            return;
        }
        context.getSharedPreferences(PREFERENCES, Context.MODE_PRIVATE)
                .edit()
                .putBoolean(NOTIFICATION_PERMISSION_REQUESTED, true)
                .apply();
        Intent intent = new Intent(context, KeePassGONotificationPermissionActivity.class);
        intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_NO_ANIMATION);
        context.startActivity(intent);
    }

    private static native void nativeRequestFrame();
}
