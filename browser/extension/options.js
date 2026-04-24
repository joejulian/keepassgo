const extOptions = globalThis.browser ?? globalThis.chrome;
const usePromiseAPI = typeof globalThis.browser !== "undefined";

function runtimeSend(message) {
  if (usePromiseAPI) {
    return extOptions.runtime.sendMessage(message);
  }
  return new Promise((resolve, reject) => {
    extOptions.runtime.sendMessage(message, (response) => {
      const error = extOptions.runtime.lastError;
      if (error) {
        reject(new Error(error.message));
        return;
      }
      resolve(response);
    });
  });
}

async function loadSettings() {
  const response = await runtimeSend({ type: "keepassgo-load-settings" });
  if (!response?.success) {
    throw new Error(response?.error || "Could not load settings.");
  }
  document.getElementById("bearer-token").value = response.settings.bearerToken || "";
  document.getElementById("best-match-only").checked = Boolean(response.settings.bestMatchOnly);
  document.getElementById("require-scheme-match").checked = Boolean(response.settings.requireSchemeMatch);
  document.getElementById("sort-results").value = response.settings.sortResults || "quality";
}

async function saveSettings(event) {
  event.preventDefault();
  const status = document.getElementById("settings-status");
  status.textContent = "Saving…";
  try {
    const response = await runtimeSend({
      type: "keepassgo-save-settings",
      settings: {
        bearerToken: document.getElementById("bearer-token").value,
        bestMatchOnly: document.getElementById("best-match-only").checked,
        requireSchemeMatch: document.getElementById("require-scheme-match").checked,
        sortResults: document.getElementById("sort-results").value
      }
    });
    if (!response?.success) {
      throw new Error(response?.error || "Could not save settings.");
    }
    status.textContent = "Saved.";
  } catch (error) {
    status.textContent = error instanceof Error ? error.message : String(error);
  }
}

document.getElementById("settings-form").addEventListener("submit", saveSettings);
void loadSettings();
