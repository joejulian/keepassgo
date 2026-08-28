package org.julianfamily.keepassgo;

import android.app.Activity;
import android.content.ComponentName;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.os.Build;
import android.os.Bundle;
import android.view.WindowManager;
import android.widget.Toast;

abstract class KeePassGOProcessTextActivity extends Activity {
    private static final int REQUEST_CREDENTIAL = 1;

    private final ProcessTextFillRequest.Field field;

    KeePassGOProcessTextActivity(ProcessTextFillRequest.Field field) {
        this.field = field;
    }

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        protectCredentialWindow();
        setResult(Activity.RESULT_CANCELED);

        if (savedInstanceState != null) {
            return;
        }

        Intent request = getIntent();
        String callingPackage = callingPackage();
        if (!ProcessTextFillRequest.isValid(
                request == null ? null : request.getAction(),
                request == null ? null : request.getType(),
                request != null && request.hasExtra(Intent.EXTRA_PROCESS_TEXT),
                request != null && request.getBooleanExtra(Intent.EXTRA_PROCESS_TEXT_READONLY, false),
                callingPackage,
                getPackageName()
        )) {
            showMessage("KeePassGO can only fill writable text selected in another app.");
            finish();
            return;
        }

        Intent picker = new Intent(this, KeePassGOAutofillPickerActivity.class);
        picker.putExtra(
                KeePassGOAutofillPickerActivity.EXTRA_TARGET,
                ProcessTextFillRequest.targetForPackage(callingPackage)
        );
        picker.putExtra(KeePassGOAutofillPickerActivity.EXTRA_PACKAGE_NAME, callingPackage);
        picker.putExtra(
                KeePassGOAutofillPickerActivity.EXTRA_CALLER_LABEL,
                callingApplicationLabel(callingPackage)
        );
        picker.putExtra(
                KeePassGOAutofillPickerActivity.EXTRA_PROCESS_TEXT_FIELD,
                field.name()
        );
        startActivityForResult(picker, REQUEST_CREDENTIAL);
    }

    @Override
    protected void onActivityResult(int requestCode, int resultCode, Intent data) {
        super.onActivityResult(requestCode, resultCode, data);
        if (requestCode != REQUEST_CREDENTIAL || resultCode != Activity.RESULT_OK || data == null) {
            finish();
            return;
        }

        String selectedText = data.getStringExtra(KeePassGOAutofillPickerActivity.EXTRA_PROCESS_TEXT_RESULT);
        if (selectedText == null || selectedText.isEmpty()) {
            showMessage("That entry has no " + ProcessTextFillRequest.fieldLabel(field) + " to fill.");
            finish();
            return;
        }

        Intent result = new Intent();
        result.putExtra(Intent.EXTRA_PROCESS_TEXT, selectedText);
        setResult(Activity.RESULT_OK, result);
        finish();
    }

    private String callingPackage() {
        String packageName = getCallingPackage();
        if (packageName != null && !packageName.trim().isEmpty()) {
            return packageName;
        }
        ComponentName activity = getCallingActivity();
        return activity == null ? "" : activity.getPackageName();
    }

    @SuppressWarnings("deprecation")
    private String callingApplicationLabel(String packageName) {
        try {
            CharSequence label = getPackageManager().getApplicationLabel(
                    getPackageManager().getApplicationInfo(packageName, 0)
            );
            return label == null ? "" : label.toString();
        } catch (PackageManager.NameNotFoundException ignored) {
            return "";
        }
    }

    private void protectCredentialWindow() {
        getWindow().addFlags(WindowManager.LayoutParams.FLAG_SECURE);
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            getWindow().setHideOverlayWindows(true);
        }
    }

    private void showMessage(String message) {
        Toast.makeText(this, message, Toast.LENGTH_LONG).show();
    }
}
