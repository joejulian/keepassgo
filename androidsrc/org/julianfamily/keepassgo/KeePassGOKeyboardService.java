package org.julianfamily.keepassgo;

import android.content.pm.ApplicationInfo;
import android.content.pm.PackageManager;
import android.graphics.Color;
import android.inputmethodservice.InputMethodService;
import android.os.Build;
import android.text.InputType;
import android.util.TypedValue;
import android.view.Gravity;
import android.view.View;
import android.view.Window;
import android.view.WindowManager;
import android.view.inputmethod.EditorInfo;
import android.view.inputmethod.InputBinding;
import android.view.inputmethod.InputConnection;
import android.view.inputmethod.InputMethodManager;
import android.widget.ArrayAdapter;
import android.widget.Button;
import android.widget.LinearLayout;
import android.widget.ListView;
import android.widget.TextView;

import java.util.ArrayList;
import java.util.List;

public final class KeePassGOKeyboardService extends InputMethodService {
    private final KeyboardFillSession session = new KeyboardFillSession();
    private final List<Candidate> candidates = new ArrayList<>();

    private ArrayAdapter<String> candidateAdapter;
    private ListView candidateList;
    private TextView header;
    private TextView status;
    private Button usernameButton;
    private Button passwordButton;
    private boolean updatingCandidates;

    @Override
    public void onCreate() {
        super.onCreate();
        Window window = getWindow() == null ? null : getWindow().getWindow();
        if (window == null) {
            return;
        }
        window.addFlags(WindowManager.LayoutParams.FLAG_SECURE);
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            window.setHideOverlayWindows(true);
        }
    }

    @Override
    public boolean onEvaluateFullscreenMode() {
        return false;
    }

    @Override
    public View onCreateInputView() {
        int padding = dp(12);
        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        root.setPadding(padding, dp(8), padding, dp(10));
        root.setBackgroundColor(Color.rgb(248, 247, 243));

        LinearLayout headerRow = new LinearLayout(this);
        headerRow.setOrientation(LinearLayout.HORIZONTAL);
        headerRow.setGravity(Gravity.CENTER_VERTICAL);

        header = new TextView(this);
        header.setTextSize(TypedValue.COMPLEX_UNIT_SP, 18);
        header.setText("KeePassGO Fill Keyboard");
        headerRow.addView(header, new LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f));

        Button switchButton = new Button(this);
        switchButton.setText("Switch keyboard");
        switchButton.setContentDescription("Switch away from KeePassGO Fill Keyboard");
        switchButton.setOnClickListener(view -> {
            if (switchToNextInputMethod(false)) {
                return;
            }
            InputMethodManager manager = getSystemService(InputMethodManager.class);
            if (manager != null) {
                manager.showInputMethodPicker();
            }
        });
        headerRow.addView(switchButton, new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.WRAP_CONTENT,
                LinearLayout.LayoutParams.WRAP_CONTENT
        ));
        root.addView(headerRow, new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT
        ));

        status = new TextView(this);
        status.setTextSize(TypedValue.COMPLEX_UNIT_SP, 14);
        status.setPadding(0, dp(4), 0, dp(8));
        status.setText("Choose a credential, then tap the field to insert.");
        root.addView(status, new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT
        ));

        candidateAdapter = new ArrayAdapter<>(this, android.R.layout.simple_list_item_single_choice, new ArrayList<>());
        candidateList = new ListView(this);
        candidateList.setAdapter(candidateAdapter);
        candidateList.setChoiceMode(ListView.CHOICE_MODE_SINGLE);
        candidateList.setFilterTouchesWhenObscured(true);
        candidateList.setOnItemClickListener((parent, view, position, id) -> {
                if (updatingCandidates) {
                    return;
                }
                if (position < 0 || position >= candidates.size()) {
                    session.select("");
                    updateFieldButtons(null);
                    setStatus("Choose a credential, then tap Username or Password.");
                    return;
                }
                Candidate selected = candidates.get(position);
                if (!session.select(selected.id)) {
                    updateFieldButtons(null);
                    setStatus("KeePassGO cannot fill this target.");
                    return;
                }
                updateFieldButtons(selected);
                setStatus("Credential selected. Tap Username or Password.");
        });
        root.addView(candidateList, new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                dp(96)
        ));

        LinearLayout actions = new LinearLayout(this);
        actions.setOrientation(LinearLayout.HORIZONTAL);
        actions.setGravity(Gravity.CENTER_VERTICAL);

        usernameButton = fieldButton("Username", KeyboardFillSession.Field.USERNAME);
        actions.addView(usernameButton, weightedButtonParams());

        passwordButton = fieldButton("Password", KeyboardFillSession.Field.PASSWORD);
        LinearLayout.LayoutParams passwordParams = weightedButtonParams();
        passwordParams.setMarginStart(dp(8));
        actions.addView(passwordButton, passwordParams);

        Button refreshButton = new Button(this);
        refreshButton.setText("Refresh");
        refreshButton.setContentDescription("Refresh KeePassGO credentials");
        refreshButton.setOnClickListener(view -> refreshCandidates());
        LinearLayout.LayoutParams refreshParams = weightedButtonParams();
        refreshParams.setMarginStart(dp(8));
        actions.addView(refreshButton, refreshParams);

        LinearLayout.LayoutParams actionsParams = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT
        );
        actionsParams.topMargin = dp(8);
        root.addView(actions, actionsParams);

        refreshCandidates();
        return root;
    }

    @Override
    public void onStartInput(EditorInfo attribute, boolean restarting) {
        super.onStartInput(attribute, restarting);
        session.startInput(verifiedTargetPackage(attribute));
        refreshCandidates();
    }

    @Override
    public void onStartInputView(EditorInfo info, boolean restarting) {
        super.onStartInputView(info, restarting);
        session.startInput(verifiedTargetPackage(info));
        refreshCandidates();
    }

    private Button fieldButton(String label, KeyboardFillSession.Field field) {
        Button button = new Button(this);
        button.setText(label);
        button.setContentDescription("Insert KeePassGO " + label.toLowerCase());
        button.setFilterTouchesWhenObscured(true);
        button.setEnabled(false);
        button.setOnClickListener(view -> fill(field));
        return button;
    }

    private void refreshCandidates() {
        if (candidateAdapter == null || candidateList == null) {
            return;
        }

        EditorInfo editor = getCurrentInputEditorInfo();
        String packageName = verifiedTargetPackage(editor);
        session.startInput(packageName);
        header.setText("KeePassGO · " + targetDescription(packageName));

        candidates.clear();
        List<String> labels = new ArrayList<>();
        String matchTarget = KeyboardFillSession.matchTarget(packageName);
        if (!matchTarget.isEmpty()) {
            for (AutofillCacheStore.Entry entry : AutofillCacheStore.chooserCandidates(this, matchTarget)) {
                boolean hasUsername = entry.username != null && !entry.username.trim().isEmpty();
                boolean hasPassword = entry.password != null && !entry.password.isEmpty();
                if (!hasUsername && !hasPassword) {
                    continue;
                }
                Candidate candidate = new Candidate(entry.id, entryLabel(entry), hasUsername, hasPassword);
                candidates.add(candidate);
                labels.add(candidate.label);
            }
        }

        String selectedEntryID = session.selectedEntryIDFor(packageName);
        int selectedPosition = -1;
        Candidate selectedCandidate = null;
        for (int i = 0; i < candidates.size(); i++) {
            if (candidates.get(i).id.equals(selectedEntryID)) {
                selectedPosition = i;
                selectedCandidate = candidates.get(i);
                break;
            }
        }
        if (!selectedEntryID.isEmpty() && selectedCandidate == null) {
            session.entryUnavailable(selectedEntryID);
        }

        updatingCandidates = true;
        candidateAdapter.clear();
        candidateAdapter.addAll(labels);
        candidateAdapter.notifyDataSetChanged();
        candidateList.setEnabled(!candidates.isEmpty() && session.hasExternalTarget());
        candidateList.clearChoices();
        if (selectedPosition >= 0) {
            candidateList.setItemChecked(selectedPosition, true);
            candidateList.setSelection(selectedPosition);
        }
        updatingCandidates = false;
        updateFieldButtons(selectedCandidate);

        if (!session.hasExternalTarget()) {
            if (KeyboardFillSession.OWN_PACKAGE.equals(packageName == null ? "" : packageName.trim())) {
                setStatus("KeePassGO never fills its own unlock screen. Use Switch keyboard to type normally.");
            } else {
                setStatus("Focus an editable field in another app to use KeePassGO.");
            }
            return;
        }
        if (editor == null || editor.inputType == InputType.TYPE_NULL) {
            setStatus("This target does not accept text from an Android keyboard.");
            updateFieldButtons(null);
            return;
        }
        if (candidates.isEmpty()) {
            setStatus("No credentials are available. Unlock KeePassGO, then tap Refresh.");
            return;
        }
        if (selectedCandidate == null) {
            setStatus("Choose a credential, then tap Username or Password.");
        } else {
            setStatus("Credential selected. Tap Username or Password.");
        }
    }

    private void fill(KeyboardFillSession.Field field) {
        EditorInfo editor = getCurrentInputEditorInfo();
        String packageName = verifiedTargetPackage(editor);
        String entryID = session.selectedEntryIDFor(packageName);
        if (entryID.isEmpty()) {
            setStatus("Choose a credential for the current app first.");
            updateFieldButtons(null);
            return;
        }

        AutofillCacheStore.Entry entry = AutofillCacheStore.findByID(this, entryID);
        if (entry == null) {
            session.entryUnavailable(entryID);
            refreshCandidates();
            setStatus("That credential is no longer available. Unlock KeePassGO and refresh.");
            return;
        }

        String value = KeyboardFillSession.valueFor(field, entry.username, entry.password);
        if (!session.canFill(packageName, entry.id, value)) {
            setStatus("That credential has no " + KeyboardFillSession.fieldLabel(field).toLowerCase() + " to insert.");
            return;
        }

        InputConnection connection = getCurrentInputConnection();
        if (connection == null || !replaceCurrentField(connection, value)) {
            setStatus("The current field rejected the KeePassGO " + KeyboardFillSession.fieldLabel(field).toLowerCase() + ".");
            return;
        }
        setStatus(KeyboardFillSession.fieldLabel(field) + " inserted. KeePassGO did not save or inspect typed text.");
    }

    private static boolean replaceCurrentField(InputConnection connection, String value) {
        connection.finishComposingText();
        if (!connection.performContextMenuAction(android.R.id.selectAll)) {
            connection.deleteSurroundingText(1_000_000, 1_000_000);
        }
        return connection.commitText(value, 1);
    }

    private void updateFieldButtons(Candidate candidate) {
        if (usernameButton == null || passwordButton == null) {
            return;
        }
        usernameButton.setEnabled(candidate != null && candidate.hasUsername);
        passwordButton.setEnabled(candidate != null && candidate.hasPassword);
    }

    private void setStatus(String message) {
        if (status != null) {
            status.setText(message);
        }
    }

    private String targetDescription(String packageName) {
        String normalizedPackage = packageName == null ? "" : packageName.trim();
        if (normalizedPackage.isEmpty()) {
            return "no target";
        }
        try {
            ApplicationInfo info = getPackageManager().getApplicationInfo(normalizedPackage, 0);
            CharSequence label = getPackageManager().getApplicationLabel(info);
            return ProcessTextFillRequest.callerDescription(label == null ? "" : label.toString(), normalizedPackage);
        } catch (PackageManager.NameNotFoundException ignored) {
            return normalizedPackage;
        }
    }

    private String verifiedTargetPackage(EditorInfo editor) {
        String packageName = editor == null || editor.packageName == null ? "" : editor.packageName.trim();
        InputBinding binding = getCurrentInputBinding();
        if (packageName.isEmpty() || binding == null) {
            return "";
        }
        String[] packages = getPackageManager().getPackagesForUid(binding.getUid());
        return KeyboardFillSession.verifiedPackage(packageName, packages);
    }

    private static String entryLabel(AutofillCacheStore.Entry entry) {
        StringBuilder label = new StringBuilder();
        String title = normalizedLabelPart(entry.title, 80);
        label.append(title.isEmpty() ? "Untitled entry" : title);
        if (entry.username != null && !entry.username.trim().isEmpty()) {
            label.append(" (").append(normalizedLabelPart(entry.username, 64)).append(")");
        }
        if (entry.path != null && !entry.path.isEmpty()) {
            label.append(" • ").append(normalizedLabelPart(String.join(" / ", entry.path), 80));
        }
        return normalizedLabelPart(label.toString(), 180);
    }

    private static String normalizedLabelPart(String raw, int maximumLength) {
        String value = raw == null ? "" : raw.trim().replaceAll("\\s+", " ");
        if (value.length() <= maximumLength) {
            return value;
        }
        return value.substring(0, maximumLength - 1).trim() + "…";
    }

    private LinearLayout.LayoutParams weightedButtonParams() {
        return new LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f);
    }

    private int dp(int value) {
        return Math.round(value * getResources().getDisplayMetrics().density);
    }

    private static final class Candidate {
        final String id;
        final String label;
        final boolean hasUsername;
        final boolean hasPassword;

        Candidate(String id, String label, boolean hasUsername, boolean hasPassword) {
            this.id = id;
            this.label = label;
            this.hasUsername = hasUsername;
            this.hasPassword = hasPassword;
        }
    }
}
