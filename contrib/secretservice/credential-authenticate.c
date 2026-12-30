#define _GNU_SOURCE
#ifndef _FORTIFY_SOURCE
#define _FORTIFY_SOURCE 3
#endif
#include <security/pam_appl.h>
#include <arpa/inet.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <pwd.h>
#include <sys/resource.h>
#include <unistd.h>

struct prompt { const char *user, *password; };

static int converse(int count, const struct pam_message **messages,
                    struct pam_response **response, void *context) {
    struct prompt *prompt = context;
    if (count < 1 || count > PAM_MAX_NUM_MSG) return PAM_CONV_ERR;
    struct pam_response *answers = calloc((size_t)count, sizeof(*answers));
    if (!answers) return PAM_BUF_ERR;
    for (int i = 0; i < count; i++) {
        if (messages[i]->msg_style == PAM_PROMPT_ECHO_OFF) answers[i].resp = strdup(prompt->password);
        else if (messages[i]->msg_style == PAM_PROMPT_ECHO_ON) answers[i].resp = strdup(prompt->user);
        else if (messages[i]->msg_style != PAM_ERROR_MSG && messages[i]->msg_style != PAM_TEXT_INFO) {
            for (int j = 0; j < i; j++) {
                if (answers[j].resp) { explicit_bzero(answers[j].resp, strlen(answers[j].resp)); free(answers[j].resp); }
            }
            free(answers);
            return PAM_CONV_ERR;
        }
        if ((messages[i]->msg_style == PAM_PROMPT_ECHO_OFF || messages[i]->msg_style == PAM_PROMPT_ECHO_ON) && !answers[i].resp) {
            for (int j = 0; j <= i; j++) {
                if (answers[j].resp) { explicit_bzero(answers[j].resp, strlen(answers[j].resp)); free(answers[j].resp); }
            }
            free(answers);
            return PAM_BUF_ERR;
        }
    }
    *response = answers;
    return PAM_SUCCESS;
}

int main(void) {
    struct rlimit limit = {0, 0};
    setrlimit(RLIMIT_CORE, &limit);
    struct passwd *user = getpwuid(getuid());
    uint32_t size;
    if (!user || fread(&size, sizeof(size), 1, stdin) != 1) return 1;
    size = ntohl(size);
    if (size < 1 || size > 4096) return 1;
    char password[4097] = {0};
    if (fread(password, 1, size, stdin) != size || memchr(password, 0, size)) return 1;
    struct prompt prompt = {user->pw_name, password};
    struct pam_conv conversation = {converse, &prompt};
    pam_handle_t *pamh = NULL;
    int result = pam_start("keepassgo-credentials", user->pw_name, &conversation, &pamh);
    if (result == PAM_SUCCESS) result = pam_authenticate(pamh, PAM_SILENT);
    if (result == PAM_SUCCESS) result = pam_acct_mgmt(pamh, PAM_SILENT);
    if (pamh) pam_end(pamh, result);
    explicit_bzero(password, sizeof(password));
    return result == PAM_SUCCESS ? 0 : 1;
}
