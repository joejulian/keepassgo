package org.julianfamily.keepassgo;

import android.app.PendingIntent;
import android.app.assist.AssistStructure;
import android.content.Intent;
import android.os.Build;
import android.os.CancellationSignal;
import android.service.autofill.AutofillService;
import android.service.autofill.Dataset;
import android.service.autofill.FillCallback;
import android.service.autofill.FillContext;
import android.service.autofill.FillRequest;
import android.service.autofill.FillResponse;
import android.service.autofill.SaveCallback;
import android.service.autofill.SaveRequest;
import android.util.Log;
import android.util.Pair;
import android.view.ViewStructure;
import android.view.autofill.AutofillId;
import android.view.autofill.AutofillValue;
import android.widget.RemoteViews;

import java.util.ArrayList;
import java.util.List;
import java.util.regex.Pattern;

public final class KeePassGOAutofillService extends AutofillService {
    private static final String TAG = "KeePassGOAutofill";
    private static final String APP_SCHEME = "androidapp://";

    @Override
    public void onConnected() {
        super.onConnected();
        Log.i(TAG, "service connected");
    }

    @Override
    public void onDisconnected() {
        Log.i(TAG, "service disconnected");
        super.onDisconnected();
    }

    @Override
    public void onFillRequest(
            FillRequest request,
            CancellationSignal cancellationSignal,
            FillCallback callback
    ) {
        try {
            Log.i(TAG, "fill request flags=" + request.getFlags());
            List<FillContext> contexts = request.getFillContexts();
            if (contexts.isEmpty()) {
                Log.i(TAG, "fill request had no contexts");
                callback.onSuccess(null);
                return;
            }

            AssistStructure structure = contexts.get(contexts.size() - 1).getStructure();
            ParsedFields fields = new ParsedFields();
            ParsedTarget target = parseWindow(structure, fields);
            AutofillFieldPlan<AutofillId> fieldPlan = AutofillFieldPlan.of(
                    fields.usernameId,
                    fields.passwordId
            );
            Log.i(
                    TAG,
                    "parsed target=" + target.matchTarget
                            + " package=" + target.packageName
                            + " usernameId=" + fields.usernameId
                            + " passwordId=" + fields.passwordId
            );
            if (fieldPlan.isEmpty()) {
                Log.i(TAG, "no username or password field found");
                callback.onSuccess(null);
                return;
            }
            if (AutofillCacheStore.hasCredentialCache(this)) {
                MobileSessionBridge.noteActivity(this);
            }

            AndroidInlineSuggestions inlineSuggestions = null;
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                inlineSuggestions = AndroidInlineSuggestions.fromRequest(request);
            }

            AutofillCacheStore.Entry entry = findBoundEntry(target.matchTarget);
            if (entry != null && !fieldPlan.canFill(entry.username, entry.password)) {
                entry = null;
            }
            if (entry == null) {
                List<AutofillCacheStore.Entry> candidates = fillableCandidates(
                        AutofillCacheStore.relevantCandidates(this, target.matchTarget),
                        fieldPlan
                );
                if (candidates.isEmpty()) {
                    FillResponse chooser = chooserResponse(target, fieldPlan, inlineSuggestions);
                    if (chooser == null) {
                        Log.i(TAG, "no autofill cache match");
                        callback.onSuccess(null);
                        return;
                    }
                    Log.i(TAG, "returning searchable chooser dataset for " + target.matchTarget);
                    callback.onSuccess(chooser);
                    return;
                }
                if (candidates.size() > 1) {
                    Log.i(TAG, "returning " + candidates.size() + " scoped autofill datasets for " + target.matchTarget);
                    callback.onSuccess(candidatesFillResponse(candidates, fieldPlan, inlineSuggestions));
                    return;
                }
                entry = candidates.get(0);
                if (entry == null) {
                    Log.i(TAG, "no autofill cache match");
                    callback.onSuccess(null);
                    return;
                }
            }
            Log.i(TAG, "matched entry title=" + entry.title + " user=" + entry.username + " host=" + entry.host);

            FillResponse response = directFillResponse(entry, fieldPlan, inlineSuggestions);
            Log.i(TAG, "returning dataset");
            callback.onSuccess(response);
        } catch (Exception err) {
            Log.e(TAG, "fill request failed", err);
            callback.onFailure(err.getMessage());
        }
    }

    @Override
    public void onSaveRequest(SaveRequest request, SaveCallback callback) {
        Log.i(TAG, "save request");
        callback.onSuccess();
    }

    private AutofillCacheStore.Entry findBoundEntry(String matchTarget) {
        String entryID = AutofillBindingStore.entryIDForTarget(this, matchTarget);
        if (!entryID.isEmpty()) {
            AutofillCacheStore.Entry bound = AutofillCacheStore.findByID(this, entryID);
            if (bound != null) {
                return bound;
            }
        }
        return null;
    }

    private FillResponse directFillResponse(
            AutofillCacheStore.Entry entry,
            AutofillFieldPlan<AutofillId> fieldPlan,
            AndroidInlineSuggestions inlineSuggestions
    ) {
        return new FillResponse.Builder()
                .addDataset(datasetForEntry(entry, fieldPlan, inlineSuggestions))
                .build();
    }

    private FillResponse candidatesFillResponse(
            List<AutofillCacheStore.Entry> entries,
            AutofillFieldPlan<AutofillId> fieldPlan,
            AndroidInlineSuggestions inlineSuggestions
    ) {
        FillResponse.Builder response = new FillResponse.Builder();
        for (AutofillCacheStore.Entry entry : entries) {
            response.addDataset(datasetForEntry(entry, fieldPlan, inlineSuggestions));
        }
        return response.build();
    }

    private Dataset datasetForEntry(
            AutofillCacheStore.Entry entry,
            AutofillFieldPlan<AutofillId> fieldPlan,
            AndroidInlineSuggestions inlineSuggestions
    ) {
        RemoteViews presentation = new RemoteViews(getPackageName(), android.R.layout.simple_list_item_1);
        String title = entry.title == null || entry.title.trim().isEmpty() ? "KeePassGO entry" : entry.title;
        String label = title;
        if (entry.username != null && !entry.username.trim().isEmpty()) {
            label += " (" + entry.username + ")";
        }
        presentation.setTextViewText(android.R.id.text1, label);

        Dataset.Builder dataset = new Dataset.Builder(presentation);
        dataset.setId(entry.id);
        boolean hasInlineValues = inlineSuggestions != null
                && inlineSuggestions.setDatasetValues(
                dataset,
                fieldPlan.usernameID(),
                entry.username,
                fieldPlan.passwordID(),
                entry.password,
                presentation,
                title,
                entry.username,
                appAttributionIntent(entry.id)
        );
        if (!hasInlineValues) {
            if (fieldPlan.usernameID() != null) {
                dataset.setValue(
                        fieldPlan.usernameID(),
                        AutofillValue.forText(entry.username == null ? "" : entry.username)
                );
            }
            if (fieldPlan.passwordID() != null) {
                dataset.setValue(
                        fieldPlan.passwordID(),
                        AutofillValue.forText(entry.password == null ? "" : entry.password)
                );
            }
        }
        return dataset.build();
    }

    private FillResponse chooserResponse(
            ParsedTarget target,
            AutofillFieldPlan<AutofillId> fieldPlan,
            AndroidInlineSuggestions inlineSuggestions
    ) {
        if (fieldPlan.isEmpty()) {
            return null;
        }
        List<AutofillCacheStore.Entry> candidates = fillableCandidates(
                AutofillCacheStore.chooserCandidates(this, target.matchTarget),
                fieldPlan
        );
        boolean requiresUnlock = candidates.isEmpty()
                && !AutofillCacheStore.hasCredentialCache(this)
                && AutofillCacheStore.hasLockedCandidates(target.matchTarget);
        if (candidates.isEmpty() && !requiresUnlock) {
            return null;
        }

        RemoteViews presentation = new RemoteViews(getPackageName(), android.R.layout.simple_list_item_1);
        presentation.setTextViewText(
                android.R.id.text1,
                requiresUnlock ? "Unlock KeePassGO" : "Search KeePassGO"
        );

        Intent intent = new Intent(this, KeePassGOAutofillPickerActivity.class);
        intent.putExtra(KeePassGOAutofillPickerActivity.EXTRA_TARGET, target.matchTarget);
        intent.putExtra(KeePassGOAutofillPickerActivity.EXTRA_PACKAGE_NAME, target.packageName);
        intent.putExtra(KeePassGOAutofillPickerActivity.EXTRA_USERNAME_ID, fieldPlan.usernameID());
        intent.putExtra(KeePassGOAutofillPickerActivity.EXTRA_PASSWORD_ID, fieldPlan.passwordID());

        PendingIntent pendingIntent = PendingIntent.getActivity(
                this,
                target.matchTarget.hashCode(),
                intent,
                PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_MUTABLE
        );

        AutofillId[] ids = fieldPlan.IDs().toArray(new AutofillId[0]);
        // The picker returns the selected credential as a Dataset. Android
        // accepts that result only for dataset-level authentication; a
        // response-level authenticator must return another FillResponse.
        Dataset.Builder searchDataset = new Dataset.Builder(presentation);
        searchDataset.setId("keepassgo-search");
        boolean hasInlineAuthentication = inlineSuggestions != null
                && inlineSuggestions.configureAuthenticationDataset(
                searchDataset,
                ids,
                pendingIntent.getIntentSender(),
                presentation,
                requiresUnlock ? "Unlock KeePassGO" : "Search KeePassGO",
                requiresUnlock ? "Continue Autofill" : "Choose a credential",
                pendingIntent
        );
        if (!hasInlineAuthentication) {
            searchDataset.setAuthentication(pendingIntent.getIntentSender());
            for (AutofillId id : ids) {
                // An explicit null filter keeps the locked search dataset
                // visible without exposing a credential value for filtering.
                searchDataset.setValue(id, null, (Pattern) null, presentation);
            }
        }
        return new FillResponse.Builder()
                .addDataset(searchDataset.build())
                .build();
    }

    private static List<AutofillCacheStore.Entry> fillableCandidates(
            List<AutofillCacheStore.Entry> entries,
            AutofillFieldPlan<AutofillId> fieldPlan
    ) {
        List<AutofillCacheStore.Entry> fillable = new ArrayList<>();
        for (AutofillCacheStore.Entry entry : entries) {
            if (fieldPlan.canFill(entry.username, entry.password)) {
                fillable.add(entry);
            }
        }
        return fillable;
    }

    private PendingIntent appAttributionIntent(String key) {
        Intent intent = getPackageManager().getLaunchIntentForPackage(getPackageName());
        if (intent == null) {
            return null;
        }
        intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
        return PendingIntent.getActivity(
                this,
                key == null ? 0 : key.hashCode(),
                intent,
                PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE
        );
    }

    private static ParsedTarget parseWindow(AssistStructure structure, ParsedFields fields) {
        String domain = "";
        final int windowCount = structure.getWindowNodeCount();
        for (int i = 0; i < windowCount; i++) {
            AssistStructure.ViewNode root = structure.getWindowNodeAt(i).getRootViewNode();
            String next = parseNode(root, fields);
            if (!next.isEmpty()) {
                domain = next;
            }
        }
        String packageName = "";
        if (structure.getActivityComponent() != null) {
            packageName = structure.getActivityComponent().getPackageName();
        }
        if (!domain.isEmpty()) {
            return new ParsedTarget(domain, packageName);
        }
        if (packageName != null && !packageName.isEmpty()) {
            return new ParsedTarget(APP_SCHEME + packageName, packageName);
        }
        return new ParsedTarget("", "");
    }

    private static String parseNode(AssistStructure.ViewNode node, ParsedFields fields) {
        String domain = "";
        if (node.getWebDomain() != null) {
            domain = node.getWebDomain();
        }

        AutofillId id = node.getAutofillId();
        if (id != null) {
            AutofillFieldClassifier.Role role = AutofillFieldClassifier.classify(signalsFor(node));
            if (fields.passwordId == null && role == AutofillFieldClassifier.Role.PASSWORD) {
                fields.passwordId = id;
            } else if (fields.usernameId == null && role == AutofillFieldClassifier.Role.USERNAME) {
                fields.usernameId = id;
            }
        }

        for (int i = 0; i < node.getChildCount(); i++) {
            String childDomain = parseNode(node.getChildAt(i), fields);
            if (!childDomain.isEmpty()) {
                domain = childDomain;
            }
        }
        return domain;
    }

    private static AutofillFieldClassifier.Signals signalsFor(AssistStructure.ViewNode node) {
        List<String> metadata = new ArrayList<>();
        String[] hints = node.getAutofillHints();
        if (hints != null) {
            for (String hint : hints) {
                if (hint != null) {
                    metadata.add(hint);
                }
            }
        }
        addMetadata(metadata, node.getHint());
        addMetadata(metadata, node.getHintIdEntry());
        addMetadata(metadata, node.getIdEntry());
        addMetadata(metadata, node.getTextIdEntry());
        addMetadata(metadata, node.getContentDescription());

        String htmlTag = "";
        ViewStructure.HtmlInfo htmlInfo = node.getHtmlInfo();
        if (htmlInfo != null) {
            htmlTag = htmlInfo.getTag();
            List<Pair<String, String>> attributes = htmlInfo.getAttributes();
            if (attributes != null) {
                for (Pair<String, String> attribute : attributes) {
                    if (attribute != null) {
                        addMetadata(metadata, attribute.first);
                        addMetadata(metadata, attribute.second);
                    }
                }
            }
        }

        return new AutofillFieldClassifier.Signals(
                node.getAutofillType(),
                node.getInputType(),
                node.getClassName(),
                htmlTag,
                metadata
        );
    }

    private static void addMetadata(List<String> metadata, CharSequence value) {
        if (value != null && value.length() > 0) {
            metadata.add(value.toString());
        }
    }

    private static final class ParsedFields {
        AutofillId usernameId;
        AutofillId passwordId;
    }

    private static final class ParsedTarget {
        final String matchTarget;
        final String packageName;

        ParsedTarget(String matchTarget, String packageName) {
            this.matchTarget = matchTarget;
            this.packageName = packageName;
        }
    }
}
