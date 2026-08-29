package org.julianfamily.keepassgo;

import android.app.ActionBar;
import android.app.Activity;
import android.app.AlertDialog;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.os.Build;
import android.os.Bundle;
import android.text.Editable;
import android.text.TextWatcher;
import android.util.TypedValue;
import android.view.Gravity;
import android.view.View;
import android.view.WindowInsets;
import android.view.WindowInsetsController;
import android.view.WindowManager;
import android.view.autofill.AutofillId;
import android.view.autofill.AutofillManager;
import android.view.autofill.AutofillValue;
import android.widget.AdapterView;
import android.widget.ArrayAdapter;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ListView;
import android.widget.TextView;
import android.widget.Toast;

import java.util.ArrayList;
import java.util.List;
import java.util.Locale;

import android.service.autofill.Dataset;

public final class KeePassGOAutofillPickerActivity extends Activity {
    static final String EXTRA_TARGET = "org.julianfamily.keepassgo.extra.AUTOFILL_TARGET";
    static final String EXTRA_PACKAGE_NAME = "org.julianfamily.keepassgo.extra.AUTOFILL_PACKAGE";
    static final String EXTRA_USERNAME_ID = "org.julianfamily.keepassgo.extra.USERNAME_ID";
    static final String EXTRA_PASSWORD_ID = "org.julianfamily.keepassgo.extra.PASSWORD_ID";
    static final String EXTRA_ACCESSIBILITY_REQUEST_TOKEN = "org.julianfamily.keepassgo.extra.ACCESSIBILITY_REQUEST_TOKEN";
    static final String EXTRA_CALLER_LABEL = "org.julianfamily.keepassgo.extra.CALLER_LABEL";
    static final String EXTRA_PROCESS_TEXT_FIELD = "org.julianfamily.keepassgo.extra.PROCESS_TEXT_FIELD";
    static final String EXTRA_PROCESS_TEXT_RESULT = "org.julianfamily.keepassgo.extra.PROCESS_TEXT_RESULT";

    private final List<AutofillCacheStore.Entry> allEntries = new ArrayList<>();
    private final List<AutofillCacheStore.Entry> visibleEntries = new ArrayList<>();
    private ArrayAdapter<String> adapter;
    private ListView entryList;
    private TextView emptyState;
    private EditText search;
    private String matchTarget = "";
    private String packageName = "";
    private String callerLabel = "";
    private AutofillId usernameID;
    private AutofillId passwordID;
    private String accessibilityRequestToken = "";
    private ProcessTextFillRequest.Field processTextField;
    private AutofillCacheStore.Entry pendingAssociationEntry;
    private boolean waitingForUnlock;

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);

        getWindow().addFlags(WindowManager.LayoutParams.FLAG_SECURE);
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            getWindow().setHideOverlayWindows(true);
        }

        ActionBar actionBar = getActionBar();
        if (actionBar != null) {
            actionBar.hide();
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            WindowInsetsController controller = getWindow().getInsetsController();
            if (controller != null) {
                controller.setSystemBarsAppearance(
                        WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS,
                        WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS
                );
            }
        } else {
            getWindow().getDecorView().setSystemUiVisibility(View.SYSTEM_UI_FLAG_LIGHT_STATUS_BAR);
        }

        Intent intent = getIntent();
        matchTarget = intent.getStringExtra(EXTRA_TARGET);
        packageName = intent.getStringExtra(EXTRA_PACKAGE_NAME);
        callerLabel = intent.getStringExtra(EXTRA_CALLER_LABEL);
        usernameID = autofillIDExtra(intent, EXTRA_USERNAME_ID);
        passwordID = autofillIDExtra(intent, EXTRA_PASSWORD_ID);
        accessibilityRequestToken = intent.getStringExtra(EXTRA_ACCESSIBILITY_REQUEST_TOKEN);
        processTextField = processTextField(intent.getStringExtra(EXTRA_PROCESS_TEXT_FIELD));

        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        int padding = dp(16);
        root.setPadding(padding, padding, padding, padding);
        root.setOnApplyWindowInsetsListener((view, insets) -> {
            int topInset;
            int bottomInset;
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                android.graphics.Insets systemBars = insets.getInsets(WindowInsets.Type.systemBars());
                topInset = systemBars.top;
                bottomInset = systemBars.bottom;
            } else {
                topInset = insets.getSystemWindowInsetTop();
                bottomInset = insets.getSystemWindowInsetBottom();
            }
            view.setPadding(padding, padding + topInset, padding, padding + bottomInset);
            return insets;
        });

        TextView title = new TextView(this);
        title.setTextSize(TypedValue.COMPLEX_UNIT_SP, 20);
        title.setGravity(Gravity.START);
        title.setPadding(0, 0, 0, dp(8));
        if (processTextField != null) {
            title.setText(
                    "Choose a KeePassGO "
                            + ProcessTextFillRequest.fieldLabel(processTextField)
                            + " for "
                            + ProcessTextFillRequest.callerDescription(callerLabel, packageName)
            );
        } else {
            title.setText(packageName == null || packageName.trim().isEmpty() ? "Search KeePassGO" : "Search KeePassGO for " + packageName);
        }
        root.addView(title, new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT
        ));

        search = new EditText(this);
        search.setHint("Search entries");
        root.addView(search, new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT
        ));

        waitingForUnlock = processTextField == null
                && (accessibilityRequestToken == null || accessibilityRequestToken.isEmpty())
                && !AutofillCacheStore.hasCredentialCache(this)
                && AutofillCacheStore.hasLockedCandidates(matchTarget);
        reloadEntries();

        adapter = new ArrayAdapter<>(this, android.R.layout.simple_list_item_1, labelsFor(visibleEntries));
        entryList = new ListView(this);
        entryList.setAdapter(adapter);
        entryList.setOnItemClickListener(this::onEntrySelected);

        emptyState = new TextView(this);
        emptyState.setPadding(0, dp(16), 0, 0);
        root.addView(emptyState, new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT
        ));
        updateEmptyState("");
        LinearLayout.LayoutParams listParams = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                0
        );
        listParams.weight = 1f;
        listParams.topMargin = dp(12);
        root.addView(entryList, listParams);

        search.addTextChangedListener(new TextWatcher() {
            @Override
            public void beforeTextChanged(CharSequence s, int start, int count, int after) {
            }

            @Override
            public void onTextChanged(CharSequence s, int start, int before, int count) {
                filterEntries(s == null ? "" : s.toString());
            }

            @Override
            public void afterTextChanged(Editable s) {
            }
        });

        setContentView(root);
        if (waitingForUnlock && !MobileSessionBridge.requestAutofillUnlock(this)) {
            waitingForUnlock = false;
            updateEmptyState("");
            Toast.makeText(
                    this,
                    "KeePassGO could not open the vault unlock screen.",
                    Toast.LENGTH_LONG
            ).show();
        }
    }

    @Override
    protected void onDestroy() {
        if (isFinishing()) {
            MobileSessionBridge.cancelAutofillUnlock(this);
        }
        super.onDestroy();
    }

    private void reloadEntries() {
        allEntries.clear();
        AutofillFieldPlan<AutofillId> fieldPlan = AutofillFieldPlan.of(usernameID, passwordID);
        for (AutofillCacheStore.Entry entry : AutofillCacheStore.chooserCandidates(this, matchTarget)) {
            if (accessibilityRequestToken != null && !accessibilityRequestToken.isEmpty()) {
                allEntries.add(entry);
            } else if (processTextField != null && !ProcessTextFillRequest.valueFor(
                    processTextField,
                    entry.username,
                    entry.password
            ).isEmpty()) {
                allEntries.add(entry);
            } else if (processTextField == null && fieldPlan.canFill(entry.username, entry.password)) {
                allEntries.add(entry);
            }
        }
        visibleEntries.clear();
        visibleEntries.addAll(allEntries);
    }

    void resumeAfterUnlock() {
        if (!AutofillCacheStore.hasCredentialCache(this)) {
            Toast.makeText(
                    this,
                    "KeePassGO unlocked, but its Autofill credentials were not available.",
                    Toast.LENGTH_LONG
            ).show();
            return;
        }
        waitingForUnlock = false;
        reloadEntries();

        AutofillFieldPlan<AutofillId> fieldPlan = AutofillFieldPlan.of(usernameID, passwordID);
        List<AutofillCacheStore.Entry> direct = new ArrayList<>();
        for (AutofillCacheStore.Entry entry : AutofillCacheStore.relevantCandidates(this, matchTarget)) {
            if (fieldPlan.canFill(entry.username, entry.password)) {
                direct.add(entry);
            }
        }
        if (direct.size() == 1) {
            completeEntrySelection(direct.get(0));
            return;
        }
        filterEntries(search == null ? "" : search.getText().toString());
    }

    private void filterEntries(String rawQuery) {
        String query = rawQuery == null ? "" : rawQuery.trim().toLowerCase(Locale.US);
        visibleEntries.clear();
        if (query.isEmpty()) {
            visibleEntries.addAll(allEntries);
        } else {
            for (AutofillCacheStore.Entry entry : allEntries) {
                if (entryLabel(entry).toLowerCase(Locale.US).contains(query)) {
                    visibleEntries.add(entry);
                }
            }
        }
        adapter.clear();
        adapter.addAll(labelsFor(visibleEntries));
        adapter.notifyDataSetChanged();
        updateEmptyState(query);
    }

    private void updateEmptyState(String query) {
        if (waitingForUnlock) {
            emptyState.setText("Unlock KeePassGO to continue this Autofill request.");
            emptyState.setVisibility(View.VISIBLE);
            entryList.setVisibility(View.GONE);
            return;
        }
        if (!visibleEntries.isEmpty()) {
            emptyState.setVisibility(View.GONE);
            entryList.setVisibility(View.VISIBLE);
            return;
        }
        if (query != null && !query.isEmpty()) {
            emptyState.setText("No KeePassGO entries match that search.");
        } else if (processTextField != null) {
            emptyState.setText(
                    "No KeePassGO entries with a "
                            + ProcessTextFillRequest.fieldLabel(processTextField)
                            + " are available. Unlock KeePassGO or add a fillable entry, then try again."
            );
        } else {
            emptyState.setText("No KeePassGO entries are available for autofill.");
        }
        emptyState.setVisibility(View.VISIBLE);
        entryList.setVisibility(View.GONE);
    }

    private void onEntrySelected(AdapterView<?> parent, View view, int position, long id) {
        if (position < 0 || position >= visibleEntries.size()) {
            setResult(Activity.RESULT_CANCELED);
            finish();
            return;
        }
        AutofillCacheStore.Entry selectedEntry = visibleEntries.get(position);
        if (processTextField == null && AndroidAppAssociationRequest.shouldOffer(matchTarget, selectedEntry.targets)) {
            showAndroidAppAssociationChoice(selectedEntry);
            return;
        }
        completeEntrySelection(selectedEntry);
    }

    private void showAndroidAppAssociationChoice(AutofillCacheStore.Entry entry) {
        String appPackage = matchTarget.substring("androidapp://".length());
        String appLabel = applicationLabel(appPackage);
        new AlertDialog.Builder(this)
                .setTitle("Use this login for " + appLabel + "?")
                .setMessage(
                        "Associate & Fill adds this app (" + appPackage
                                + ") to the vault entry as an ANDROIDAPP field. "
                                + "Fill Once uses it without changing the entry."
                )
                .setPositiveButton("Associate & Fill", (dialog, which) -> associateAndCompleteEntrySelection(entry))
                .setNegativeButton("Fill Once", (dialog, which) -> completeEntrySelection(entry))
                .setNeutralButton("Cancel", null)
                .show();
    }

    private void associateAndCompleteEntrySelection(AutofillCacheStore.Entry entry) {
        pendingAssociationEntry = entry;
        if (!MobileSessionBridge.requestAutofillAssociation(this, entry.id, matchTarget)) {
            pendingAssociationEntry = null;
            Toast.makeText(
                    this,
                    "KeePassGO could not add this app to the vault entry.",
                    Toast.LENGTH_LONG
            ).show();
            return;
        }
        Toast.makeText(
                this,
                "Saving this app to the vault entry.",
                Toast.LENGTH_SHORT
        ).show();
    }

    void completePendingAndroidAppAssociation(String message) {
        AutofillCacheStore.Entry entry = pendingAssociationEntry;
        pendingAssociationEntry = null;
        if (entry == null) {
            return;
        }
        if (message != null && !message.trim().isEmpty()) {
            Toast.makeText(this, message, Toast.LENGTH_LONG).show();
            return;
        }
        Toast.makeText(this, "App added to the vault entry.", Toast.LENGTH_SHORT).show();
        completeEntrySelection(entry);
    }

    private String applicationLabel(String appPackage) {
        try {
            CharSequence label = getPackageManager().getApplicationLabel(
                    getPackageManager().getApplicationInfo(appPackage, 0)
            );
            if (label != null && !label.toString().trim().isEmpty()) {
                return label.toString().trim();
            }
        } catch (PackageManager.NameNotFoundException ignored) {
            // The verified package name remains an accurate fallback label.
        }
        return appPackage;
    }

    private void completeEntrySelection(AutofillCacheStore.Entry selectedEntry) {
        if (AndroidAppAssociationRequest.isValidTarget(matchTarget)
                && !AndroidAppAssociationRequest.shouldOffer(matchTarget, selectedEntry.targets)) {
            AutofillBindingStore.rememberBinding(this, matchTarget, selectedEntry.id);
        }

        if (accessibilityRequestToken != null && !accessibilityRequestToken.isEmpty()) {
            boolean accepted = KeePassGOAccessibilityService.submitPickerSelection(
                    accessibilityRequestToken,
                    selectedEntry.id
            );
            if (accepted) {
                MobileSessionBridge.noteActivity(this);
            }
            setResult(accepted ? Activity.RESULT_OK : Activity.RESULT_CANCELED);
            finish();
            return;
        }

        AutofillCacheStore.Entry entry = AutofillCacheStore.findByID(this, selectedEntry.id);
        if (entry == null) {
            Toast.makeText(
                    this,
                    "That KeePassGO entry is no longer available. Unlock KeePassGO and try again.",
                    Toast.LENGTH_LONG
            ).show();
            setResult(Activity.RESULT_CANCELED);
            finish();
            return;
        }
        if (processTextField != null) {
            String selectedText = ProcessTextFillRequest.valueFor(
                    processTextField,
                    entry.username,
                    entry.password
            );
            if (selectedText.isEmpty()) {
                Toast.makeText(
                        this,
                        "That entry has no " + ProcessTextFillRequest.fieldLabel(processTextField) + " to fill.",
                        Toast.LENGTH_LONG
                ).show();
                return;
            }
            Intent result = new Intent();
            result.putExtra(EXTRA_PROCESS_TEXT_RESULT, selectedText);
            MobileSessionBridge.noteActivity(this);
            setResult(Activity.RESULT_OK, result);
            finish();
            return;
        }
        if (usernameID == null && passwordID == null) {
            setResult(Activity.RESULT_CANCELED);
            finish();
            return;
        }
        AutofillFieldPlan<AutofillId> fieldPlan = AutofillFieldPlan.of(usernameID, passwordID);
        if (!fieldPlan.canFill(entry.username, entry.password)) {
            Toast.makeText(
                    this,
                    "That entry has no value for the current login step.",
                    Toast.LENGTH_LONG
            ).show();
            return;
        }
        MobileSessionBridge.noteActivity(this);
        Dataset.Builder dataset = new Dataset.Builder();
        dataset.setId(entry.id);
        if (usernameID != null && entry.username != null && !entry.username.isEmpty()) {
            dataset.setValue(usernameID, AutofillValue.forText(entry.username));
        }
        if (passwordID != null) {
            dataset.setValue(passwordID, AutofillValue.forText(entry.password));
        }

        Intent result = new Intent();
        result.putExtra(AutofillManager.EXTRA_AUTHENTICATION_RESULT, dataset.build());
        setResult(Activity.RESULT_OK, result);
        finish();
    }

    private static List<String> labelsFor(List<AutofillCacheStore.Entry> entries) {
        List<String> labels = new ArrayList<>(entries.size());
        for (AutofillCacheStore.Entry entry : entries) {
            labels.add(entryLabel(entry));
        }
        return labels;
    }

    private static String entryLabel(AutofillCacheStore.Entry entry) {
        StringBuilder label = new StringBuilder();
        label.append(entry.title == null || entry.title.trim().isEmpty() ? "Untitled entry" : entry.title.trim());
        if (entry.username != null && !entry.username.trim().isEmpty()) {
            label.append(" (").append(entry.username.trim()).append(")");
        }
        if (entry.path != null && !entry.path.isEmpty()) {
            label.append(" • ").append(String.join(" / ", entry.path));
        }
        return label.toString();
    }

    private int dp(int value) {
        return Math.round(value * getResources().getDisplayMetrics().density);
    }

    private static ProcessTextFillRequest.Field processTextField(String rawField) {
        if (rawField == null || rawField.isEmpty()) {
            return null;
        }
        try {
            return ProcessTextFillRequest.Field.valueOf(rawField);
        } catch (IllegalArgumentException ignored) {
            return null;
        }
    }

    @SuppressWarnings("deprecation")
    private static AutofillId autofillIDExtra(Intent intent, String name) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            return intent.getParcelableExtra(name, AutofillId.class);
        }
        return intent.getParcelableExtra(name);
    }
}
