package org.julianfamily.keepassgo;

import android.annotation.TargetApi;
import android.app.PendingIntent;
import android.app.slice.Slice;
import android.app.slice.SliceSpec;
import android.content.IntentSender;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.service.autofill.Dataset;
import android.service.autofill.FillRequest;
import android.service.autofill.InlinePresentation;
import android.util.Log;
import android.view.autofill.AutofillId;
import android.view.autofill.AutofillValue;
import android.view.inputmethod.InlineSuggestionsRequest;
import android.widget.RemoteViews;
import android.widget.inline.InlinePresentationSpec;

import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import java.util.regex.Pattern;

@TargetApi(Build.VERSION_CODES.R)
final class AndroidInlineSuggestions {
    private static final String TAG = "KeePassGOAutofill";

    // Android keyboards render the stable AndroidX inline-autofill V1 Slice
    // contract. Keeping this small adapter local avoids pulling a UI library
    // into the repository's javac-only Android integration build.
    private static final String VERSION = "androidx.autofill.inline.ui.version:v1";
    private static final String VERSIONS_KEY = "androidx.autofill.inline.ui.version:key";
    private static final String SLICE_URI = "inline.slice";
    private static final String TITLE_HINT = "inline_title";
    private static final String SUBTITLE_HINT = "inline_subtitle";
    private static final String ATTRIBUTION_HINT = "inline_attribution";
    private static final String CONTENT_DESCRIPTION_HINT = "inline_content_description";

    private final List<InlinePresentationSpec> specs;
    private int remaining;
    private int nextSpec;

    private AndroidInlineSuggestions(List<InlinePresentationSpec> specs, int maxSuggestionCount) {
        this.specs = specs;
        this.remaining = maxSuggestionCount;
    }

    static AndroidInlineSuggestions fromRequest(FillRequest request) {
        try {
            InlineSuggestionsRequest inlineRequest = request.getInlineSuggestionsRequest();
            if (inlineRequest == null || inlineRequest.getMaxSuggestionCount() == 0) {
                return null;
            }

            List<InlinePresentationSpec> supportedSpecs = new ArrayList<>();
            for (InlinePresentationSpec spec : inlineRequest.getInlinePresentationSpecs()) {
                if (supportsV1(spec)) {
                    supportedSpecs.add(spec);
                }
            }
            if (supportedSpecs.isEmpty()) {
                return null;
            }
            return new AndroidInlineSuggestions(
                    supportedSpecs,
                    inlineRequest.getMaxSuggestionCount()
            );
        } catch (RuntimeException err) {
            Log.w(TAG, "inline suggestion request was not usable", err);
            return null;
        }
    }

    boolean setDatasetValues(
            Dataset.Builder dataset,
            AutofillId usernameID,
            CharSequence username,
            AutofillId passwordID,
            CharSequence password,
            RemoteViews menuPresentation,
            CharSequence title,
            CharSequence subtitle,
            PendingIntent attribution
    ) {
        InlinePresentation inline = safeNextPresentation(title, subtitle, attribution);
        if (inline == null) {
            return false;
        }
        if (usernameID != null) {
            dataset.setValue(
                    usernameID,
                    AutofillValue.forText(username == null ? "" : username),
                    menuPresentation,
                    inline
            );
        }
        if (passwordID != null) {
            dataset.setValue(
                    passwordID,
                    AutofillValue.forText(password == null ? "" : password),
                    menuPresentation,
                    inline
            );
        }
        return usernameID != null || passwordID != null;
    }

    boolean configureAuthenticationDataset(
            Dataset.Builder dataset,
            AutofillId[] ids,
            IntentSender authentication,
            RemoteViews menuPresentation,
            CharSequence title,
            CharSequence subtitle,
            PendingIntent attribution
    ) {
        InlinePresentation inline = safeNextPresentation(title, subtitle, attribution);
        if (inline == null) {
            return false;
        }
        dataset.setAuthentication(authentication);
        for (AutofillId id : ids) {
            dataset.setValue(id, null, (Pattern) null, menuPresentation, inline);
        }
        return true;
    }

    private InlinePresentation nextPresentation(
            CharSequence title,
            CharSequence subtitle,
            PendingIntent attribution
    ) {
        if (remaining <= 0 || attribution == null || title == null || title.length() == 0) {
            return null;
        }
        InlinePresentationSpec spec = specs.get(nextSpec % specs.size());
        nextSpec++;
        remaining--;

        Slice.Builder slice = new Slice.Builder(
                Uri.parse(SLICE_URI),
                new SliceSpec(VERSION, 1)
        );
        slice.addText(title, null, Collections.singletonList(TITLE_HINT));
        if (subtitle != null && subtitle.length() > 0) {
            slice.addText(subtitle, null, Collections.singletonList(SUBTITLE_HINT));
        }
        Slice attributionSlice = new Slice.Builder(slice)
                .addHints(Collections.singletonList(ATTRIBUTION_HINT))
                .build();
        slice.addAction(attribution, attributionSlice, null);
        String description = subtitle == null || subtitle.length() == 0
                ? "KeePassGO credential " + title
                : "KeePassGO credential " + title + ", " + subtitle;
        slice.addText(
                description,
                null,
                Collections.singletonList(CONTENT_DESCRIPTION_HINT)
        );
        return new InlinePresentation(slice.build(), spec, false);
    }

    private InlinePresentation safeNextPresentation(
            CharSequence title,
            CharSequence subtitle,
            PendingIntent attribution
    ) {
        try {
            return nextPresentation(title, subtitle, attribution);
        } catch (RuntimeException err) {
            Log.w(TAG, "could not build inline suggestion; using menu presentation", err);
            return null;
        }
    }

    private static boolean supportsV1(InlinePresentationSpec spec) {
        if (spec == null) {
            return false;
        }
        Bundle style = spec.getStyle();
        if (style == null) {
            return false;
        }
        ArrayList<String> versions = style.getStringArrayList(VERSIONS_KEY);
        return versions != null && versions.contains(VERSION);
    }
}
