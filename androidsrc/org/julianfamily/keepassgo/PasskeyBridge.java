package org.julianfamily.keepassgo;

import android.app.Activity;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.graphics.drawable.Icon;
import android.os.Build;
import android.os.Bundle;
import android.os.CancellationSignal;

import org.json.JSONObject;

public final class PasskeyBridge {
    private static final String ACTION_CREATE = "org.julianfamily.keepassgo.PASSKEY_CREATE";
    private static final String ACTION_GET = "org.julianfamily.keepassgo.PASSKEY_GET";
    private static final String EXTRA_REQUEST_JSON = "request-json";
    private static final String FEATURE_CREDENTIALS = "android.software.credentials";

    private static String result = "";
    private static String error = "";
    private static boolean pending;

    private PasskeyBridge() {
    }

    public static boolean available(Context context) {
        return Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE
                && context.getPackageManager().hasSystemFeature(FEATURE_CREDENTIALS);
    }

    public static void requestCreate(Context context, String requestJson) {
        request(context, ACTION_CREATE, requestJson);
    }

    public static void requestGet(Context context, String requestJson) {
        request(context, ACTION_GET, requestJson);
    }

    private static synchronized void request(Context context, String action, String requestJson) {
        clearResult();
        if (!available(context)) {
            setError("Passkeys require Android 14 or newer with Credential Manager enabled.");
            return;
        }
        if (requestJson == null || requestJson.isEmpty()) {
            setError("KeePassGO could not create a passkey request.");
            return;
        }
        pending = true;
        Intent intent = new Intent(context, KeePassGOPasskeyActivity.class);
        intent.setAction(action);
        intent.putExtra(EXTRA_REQUEST_JSON, requestJson);
        intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_NO_ANIMATION);
        try {
            context.startActivity(intent);
        } catch (RuntimeException exception) {
            setError("Android Credential Manager could not be opened.");
        }
    }

    static void begin(Activity activity, Intent intent) {
        if (!available(activity)) {
            setError("Passkeys require Android 14 or newer with Credential Manager enabled.");
            finish(activity);
            return;
        }
        String requestJson = intent == null ? null : intent.getStringExtra(EXTRA_REQUEST_JSON);
        String action = intent == null ? null : intent.getAction();
        if (requestJson == null || requestJson.isEmpty()) {
            setError("KeePassGO received an empty passkey request.");
            finish(activity);
            return;
        }
        if (ACTION_CREATE.equals(action)) {
            Api34.create(activity, requestJson);
        } else if (ACTION_GET.equals(action)) {
            Api34.get(activity, requestJson);
        } else {
            setError("KeePassGO received an unknown passkey request.");
            finish(activity);
        }
    }

    public static synchronized String consumeResult() {
        String value = result;
        result = "";
        return value;
    }

    public static synchronized String consumeError() {
        String value = error;
        error = "";
        return value;
    }

    public static synchronized boolean pending() {
        return pending;
    }

    private static synchronized void setResult(String value) {
        result = value == null ? "" : value;
        error = "";
        pending = false;
        MobileSessionBridge.requestFrame();
    }

    private static synchronized void setError(String message) {
        result = "";
        error = message == null || message.isEmpty() ? "Passkey request failed." : message;
        pending = false;
        MobileSessionBridge.requestFrame();
    }

    private static synchronized void clearResult() {
        result = "";
        error = "";
        pending = false;
    }

    private static void finish(Activity activity) {
        activity.finish();
        MobileSessionBridge.requestFrame();
    }

    private static final class Api34 {
        private static final String TYPE_PUBLIC_KEY =
                "androidx.credentials.TYPE_PUBLIC_KEY_CREDENTIAL";
        private static final String KEY_SUBTYPE = "androidx.credentials.BUNDLE_KEY_SUBTYPE";
        private static final String KEY_REQUEST_JSON =
                "androidx.credentials.BUNDLE_KEY_REQUEST_JSON";
        private static final String KEY_CLIENT_DATA_HASH =
                "androidx.credentials.BUNDLE_KEY_CLIENT_DATA_HASH";
        private static final String KEY_AUTO_SELECT =
                "androidx.credentials.BUNDLE_KEY_IS_AUTO_SELECT_ALLOWED";
        private static final String KEY_PREFER_IMMEDIATE =
                "androidx.credentials.BUNDLE_KEY_PREFER_IMMEDIATELY_AVAILABLE_CREDENTIALS";
        private static final String KEY_DISPLAY_INFO =
                "androidx.credentials.BUNDLE_KEY_REQUEST_DISPLAY_INFO";
        private static final String KEY_USER_ID = "androidx.credentials.BUNDLE_KEY_USER_ID";
        private static final String KEY_USER_DISPLAY_NAME =
                "androidx.credentials.BUNDLE_KEY_USER_DISPLAY_NAME";
        private static final String KEY_CREDENTIAL_ICON =
                "androidx.credentials.BUNDLE_KEY_CREDENTIAL_TYPE_ICON";
        private static final String SUBTYPE_CREATE =
                "androidx.credentials.BUNDLE_VALUE_SUBTYPE_CREATE_PUBLIC_KEY_CREDENTIAL_REQUEST";
        private static final String SUBTYPE_GET =
                "androidx.credentials.BUNDLE_VALUE_SUBTYPE_GET_PUBLIC_KEY_CREDENTIAL_OPTION";
        private static final String KEY_REGISTRATION_RESPONSE =
                "androidx.credentials.BUNDLE_KEY_REGISTRATION_RESPONSE_JSON";
        private static final String KEY_AUTHENTICATION_RESPONSE =
                "androidx.credentials.BUNDLE_KEY_AUTHENTICATION_RESPONSE_JSON";

        private Api34() {
        }

        static void create(Activity activity, String requestJson) {
            try {
                android.credentials.CredentialManager manager =
                        activity.getSystemService(android.credentials.CredentialManager.class);
                if (manager == null) {
                    setError("Android Credential Manager is unavailable.");
                    finish(activity);
                    return;
                }

                Bundle credentialData = publicKeyBundle(requestJson, SUBTYPE_CREATE);
                credentialData.putBoolean(KEY_AUTO_SELECT, false);
                credentialData.putBoolean(KEY_PREFER_IMMEDIATE, false);
                credentialData.putBundle(KEY_DISPLAY_INFO, displayInfo(activity, requestJson));
                Bundle candidateData = publicKeyBundle(requestJson, SUBTYPE_CREATE);
                candidateData.putBoolean(KEY_AUTO_SELECT, false);

                android.credentials.CreateCredentialRequest request =
                        new android.credentials.CreateCredentialRequest.Builder(
                                TYPE_PUBLIC_KEY,
                                credentialData,
                                candidateData)
                                .setIsSystemProviderRequired(false)
                                .setAlwaysSendAppInfoToProvider(true)
                                .build();
                manager.createCredential(
                        activity,
                        request,
                        new CancellationSignal(),
                        activity.getMainExecutor(),
                        new android.os.OutcomeReceiver<
                                android.credentials.CreateCredentialResponse,
                                android.credentials.CreateCredentialException>() {
                            @Override
                            public void onResult(
                                    android.credentials.CreateCredentialResponse response) {
                                setResult(response.getData().getString(KEY_REGISTRATION_RESPONSE));
                                finish(activity);
                            }

                            @Override
                            public void onError(
                                    android.credentials.CreateCredentialException exception) {
                                setError(credentialError(exception.getType()));
                                finish(activity);
                            }
                        });
            } catch (Exception exception) {
                setError("Android could not create this passkey.");
                finish(activity);
            }
        }

        static void get(Activity activity, String requestJson) {
            try {
                android.credentials.CredentialManager manager =
                        activity.getSystemService(android.credentials.CredentialManager.class);
                if (manager == null) {
                    setError("Android Credential Manager is unavailable.");
                    finish(activity);
                    return;
                }

                Bundle retrievalData = publicKeyBundle(requestJson, SUBTYPE_GET);
                Bundle candidateData = publicKeyBundle(requestJson, SUBTYPE_GET);
                android.credentials.CredentialOption option =
                        new android.credentials.CredentialOption.Builder(
                                TYPE_PUBLIC_KEY,
                                retrievalData,
                                candidateData)
                                .setIsSystemProviderRequired(false)
                                .build();
                android.credentials.GetCredentialRequest request =
                        new android.credentials.GetCredentialRequest.Builder(new Bundle())
                                .addCredentialOption(option)
                                .setAlwaysSendAppInfoToProvider(true)
                                .build();
                manager.getCredential(
                        activity,
                        request,
                        new CancellationSignal(),
                        activity.getMainExecutor(),
                        new android.os.OutcomeReceiver<
                                android.credentials.GetCredentialResponse,
                                android.credentials.GetCredentialException>() {
                            @Override
                            public void onResult(android.credentials.GetCredentialResponse response) {
                                android.credentials.Credential credential = response.getCredential();
                                if (!TYPE_PUBLIC_KEY.equals(credential.getType())) {
                                    setError("Android returned an unexpected credential type.");
                                } else {
                                    setResult(credential.getData().getString(
                                            KEY_AUTHENTICATION_RESPONSE));
                                }
                                finish(activity);
                            }

                            @Override
                            public void onError(android.credentials.GetCredentialException exception) {
                                setError(credentialError(exception.getType()));
                                finish(activity);
                            }
                        });
            } catch (Exception exception) {
                setError("Android could not use this passkey.");
                finish(activity);
            }
        }

        private static Bundle publicKeyBundle(String requestJson, String subtype) {
            Bundle data = new Bundle();
            data.putString(KEY_SUBTYPE, subtype);
            data.putString(KEY_REQUEST_JSON, requestJson);
            data.putByteArray(KEY_CLIENT_DATA_HASH, null);
            return data;
        }

        private static Bundle displayInfo(Context context, String requestJson) throws Exception {
            JSONObject user = new JSONObject(requestJson).getJSONObject("user");
            Bundle display = new Bundle();
            display.putCharSequence(KEY_USER_ID, user.getString("name"));
            display.putCharSequence(
                    KEY_USER_DISPLAY_NAME,
                    user.optString("displayName", "KeePassGO vault"));
            display.putParcelable(
                    KEY_CREDENTIAL_ICON,
                    Icon.createWithResource(context, android.R.drawable.ic_lock_lock));
            return display;
        }

        private static String credentialError(String type) {
            if (android.credentials.GetCredentialException.TYPE_USER_CANCELED.equals(type)
                    || android.credentials.CreateCredentialException.TYPE_USER_CANCELED.equals(type)) {
                return "Passkey request canceled.";
            }
            if (android.credentials.GetCredentialException.TYPE_NO_CREDENTIAL.equals(type)) {
                return "No enrolled passkey or security key was available.";
            }
            return "Android Credential Manager could not complete the passkey request.";
        }
    }
}
