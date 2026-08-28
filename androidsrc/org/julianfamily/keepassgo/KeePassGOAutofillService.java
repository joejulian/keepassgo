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
            Log.i(
                    TAG,
                    "parsed target=" + target.matchTarget
                            + " package=" + target.packageName
                            + " usernameId=" + fields.usernameId
                            + " passwordId=" + fields.passwordId
            );
            if (fields.passwordId == null) {
                Log.i(TAG, "no password field found");
                callback.onSuccess(null);
                return;
            }

            AndroidInlineSuggestions inlineSuggestions = null;
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                inlineSuggestions = AndroidInlineSuggestions.fromRequest(request);
            }

            AutofillCacheStore.Entry entry = findBoundEntry(target.matchTarget);
            if (entry == null) {
                List<AutofillCacheStore.Entry> candidates = AutofillCacheStore.relevantCandidates(this, target.matchTarget);
                if (candidates.isEmpty()) {
                    FillResponse chooser = chooserResponse(target, fields, inlineSuggestions);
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
                    callback.onSuccess(candidatesFillResponse(candidates, fields, inlineSuggestions));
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

            FillResponse response = directFillResponse(entry, fields, inlineSuggestions);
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
            ParsedFields fields,
            AndroidInlineSuggestions inlineSuggestions
    ) {
        return new FillResponse.Builder()
                .addDataset(datasetForEntry(entry, fields, inlineSuggestions))
                .build();
    }

    private FillResponse candidatesFillResponse(
            List<AutofillCacheStore.Entry> entries,
            ParsedFields fields,
            AndroidInlineSuggestions inlineSuggestions
    ) {
        FillResponse.Builder response = new FillResponse.Builder();
        for (AutofillCacheStore.Entry entry : entries) {
            response.addDataset(datasetForEntry(entry, fields, inlineSuggestions));
        }
        return response.build();
    }

    private Dataset datasetForEntry(
            AutofillCacheStore.Entry entry,
            ParsedFields fields,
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
                fields.usernameId,
                entry.username,
                fields.passwordId,
                entry.password,
                presentation,
                title,
                entry.username,
                appAttributionIntent(entry.id)
        );
        if (!hasInlineValues) {
            if (fields.usernameId != null) {
                dataset.setValue(
                        fields.usernameId,
                        AutofillValue.forText(entry.username == null ? "" : entry.username)
                );
            }
            dataset.setValue(
                    fields.passwordId,
                    AutofillValue.forText(entry.password == null ? "" : entry.password)
            );
        }
        return dataset.build();
    }

    private FillResponse chooserResponse(
            ParsedTarget target,
            ParsedFields fields,
            AndroidInlineSuggestions inlineSuggestions
    ) {
        if (fields.passwordId == null) {
            return null;
        }
        List<AutofillCacheStore.Entry> candidates = AutofillCacheStore.chooserCandidates(this, target.matchTarget);
        if (candidates.isEmpty()) {
            return null;
        }

        RemoteViews presentation = new RemoteViews(getPackageName(), android.R.layout.simple_list_item_1);
        presentation.setTextViewText(android.R.id.text1, "Search KeePassGO");

        Intent intent = new Intent(this, KeePassGOAutofillPickerActivity.class);
        intent.putExtra(KeePassGOAutofillPickerActivity.EXTRA_TARGET, target.matchTarget);
        intent.putExtra(KeePassGOAutofillPickerActivity.EXTRA_PACKAGE_NAME, target.packageName);
        intent.putExtra(KeePassGOAutofillPickerActivity.EXTRA_USERNAME_ID, fields.usernameId);
        intent.putExtra(KeePassGOAutofillPickerActivity.EXTRA_PASSWORD_ID, fields.passwordId);

        PendingIntent pendingIntent = PendingIntent.getActivity(
                this,
                target.matchTarget.hashCode(),
                intent,
                PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_MUTABLE
        );

        AutofillId[] ids;
        if (fields.usernameId != null) {
            ids = new AutofillId[]{fields.usernameId, fields.passwordId};
        } else {
            ids = new AutofillId[]{fields.passwordId};
        }
        FillResponse.Builder response = new FillResponse.Builder();
        boolean hasInlineAuthentication = inlineSuggestions != null
                && inlineSuggestions.setAuthentication(
                response,
                ids,
                pendingIntent.getIntentSender(),
                presentation,
                "Search KeePassGO",
                "Choose a credential",
                pendingIntent
        );
        if (!hasInlineAuthentication) {
            response.setAuthentication(ids, pendingIntent.getIntentSender(), presentation);
        }
        return response.build();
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
