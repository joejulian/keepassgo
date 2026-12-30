#define _GNU_SOURCE
#ifndef _FORTIFY_SOURCE
#define _FORTIFY_SOURCE 3
#endif
#include <security/pam_modules.h>
#include <security/pam_ext.h>
#include <arpa/inet.h>
#include <errno.h>
#include <fcntl.h>
#include <signal.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/wait.h>
#include <syslog.h>
#include <time.h>
#include <unistd.h>

#ifndef CREDENTIAL_HELPER
#define CREDENTIAL_HELPER "/usr/local/lib/keepassgo-secretservice/credential_store.py"
#endif

static const char *data_name = "keepassgo-credential-passwords-v1";
struct passwords { char *login, *old, *next; };

static void erase(char *value) {
    if (value) { explicit_bzero(value, strlen(value)); free(value); }
}

static int send_all(int fd, const void *data, size_t size) {
    const char *cursor = data;
    while (size) {
        ssize_t count = send(fd, cursor, size, MSG_NOSIGNAL);
        if (count < 0 && errno == EINTR) continue;
        if (count <= 0) return -1;
        cursor += count;
        size -= (size_t)count;
    }
    return 0;
}

static int send_password(int fd, const char *password) {
    size_t size = password ? strlen(password) : 0;
    if (size > 4096) return -1;
    uint32_t header = htonl((uint32_t)size);
    return send_all(fd, &header, sizeof(header)) || send_all(fd, password, size);
}

static int run_helper(pam_handle_t *pamh, const char *action,
                      const char *first, const char *second) {
    const char *user = NULL;
    if (pam_get_user(pamh, &user, NULL) != PAM_SUCCESS || !user) return -1;
    int pair[2];
    if (socketpair(AF_UNIX, SOCK_STREAM | SOCK_CLOEXEC, 0, pair)) return -1;
    pid_t child = fork();
    if (child == 0) {
        close(pair[0]);
        if (dup2(pair[1], STDIN_FILENO) < 0) _exit(126);
        int discard = open("/dev/null", O_WRONLY | O_CLOEXEC);
        if (discard < 0 || dup2(discard, STDOUT_FILENO) < 0 || dup2(discard, STDERR_FILENO) < 0)
            _exit(126);
        if (close_range(3, ~0U, 0)) _exit(126);
        char *environment[] = {"PATH=/usr/bin:/bin", "LANG=C.UTF-8", NULL};
        char *arguments[] = {"/usr/bin/python3", "-I", CREDENTIAL_HELPER,
                            (char *)action, (char *)user, NULL};
        execve(arguments[0], arguments, environment);
        _exit(127);
    }
    close(pair[1]);
    if (child < 0) { close(pair[0]); return -1; }
    int sent = first ? send_password(pair[0], first) : 0;
    if (!sent && second) sent = send_password(pair[0], second);
    close(pair[0]);
    struct timespec start, now, delay = {.tv_nsec = 10000000};
    if (clock_gettime(CLOCK_MONOTONIC, &start)) { kill(child, SIGKILL); sent = -1; }
    int status = 0;
    for (;;) {
        pid_t waited = waitpid(child, &status, WNOHANG);
        if (waited == child) break;
        if (waited < 0 && errno != EINTR) return -1;
        clock_gettime(CLOCK_MONOTONIC, &now);
        if (sent || now.tv_sec - start.tv_sec >= 10) {
            kill(child, SIGKILL);
            while (waitpid(child, &status, 0) < 0 && errno == EINTR) {}
            return -1;
        }
        nanosleep(&delay, NULL);
    }
    return WIFEXITED(status) && WEXITSTATUS(status) == 0 ? 0 : -1;
}

static void cleanup(pam_handle_t *pamh, void *value, int status) {
    struct passwords *passwords = value;
    if (!(status & PAM_DATA_REPLACE) && (status & ~PAM_DATA_SILENT) == PAM_SUCCESS
            && passwords->next) {
        if (run_helper(pamh, "pam-rekey", passwords->old ? passwords->old : "", passwords->next))
            pam_syslog(pamh, LOG_NOTICE, "API credential password update failed; encrypted keys were preserved");
    }
    erase(passwords->login);
    erase(passwords->old);
    erase(passwords->next);
    explicit_bzero(passwords, sizeof(*passwords));
    free(passwords);
}

static struct passwords *get_passwords(pam_handle_t *pamh) {
    const void *value = NULL;
    if (pam_get_data(pamh, data_name, &value) == PAM_SUCCESS) return (struct passwords *)value;
    struct passwords *passwords = calloc(1, sizeof(*passwords));
    if (!passwords) return NULL;
    if (pam_set_data(pamh, data_name, passwords, cleanup) != PAM_SUCCESS) {
        free(passwords);
        return NULL;
    }
    return passwords;
}

PAM_EXTERN int pam_sm_authenticate(pam_handle_t *pamh, int flags, int argc, const char **argv) {
    (void)flags; (void)argc; (void)argv;
    const void *token = NULL;
    if (pam_get_item(pamh, PAM_AUTHTOK, &token) != PAM_SUCCESS || !token || !*(const char *)token)
        return PAM_IGNORE;
    struct passwords *passwords = get_passwords(pamh);
    if (passwords) { erase(passwords->login); passwords->login = strdup(token); }
    return PAM_IGNORE;
}

PAM_EXTERN int pam_sm_setcred(pam_handle_t *pamh, int flags, int argc, const char **argv) {
    (void)pamh; (void)flags; (void)argc; (void)argv;
    return PAM_IGNORE;
}

PAM_EXTERN int pam_sm_open_session(pam_handle_t *pamh, int flags, int argc, const char **argv) {
    (void)flags; (void)argc; (void)argv;
    const void *value = NULL;
    if (pam_get_data(pamh, data_name, &value) == PAM_SUCCESS) {
        struct passwords *passwords = (struct passwords *)value;
        if (passwords->login && run_helper(pamh, "pam-unlock", passwords->login, NULL))
            pam_syslog(pamh, LOG_NOTICE, "API credentials remain locked");
        erase(passwords->login);
        passwords->login = NULL;
    }
    return PAM_IGNORE;
}

PAM_EXTERN int pam_sm_close_session(pam_handle_t *pamh, int flags, int argc, const char **argv) {
    (void)flags; (void)argc; (void)argv;
    if (run_helper(pamh, "pam-lock", NULL, NULL))
        pam_syslog(pamh, LOG_NOTICE, "API credential logout cleanup failed");
    return PAM_IGNORE;
}

PAM_EXTERN int pam_sm_chauthtok(pam_handle_t *pamh, int flags, int argc, const char **argv) {
    (void)argc; (void)argv;
    if (flags & PAM_PRELIM_CHECK) return PAM_IGNORE;
    const void *old = NULL, *next = NULL;
    if (pam_get_item(pamh, PAM_AUTHTOK, &next) != PAM_SUCCESS || !next) return PAM_IGNORE;
    pam_get_item(pamh, PAM_OLDAUTHTOK, &old);
    struct passwords *passwords = get_passwords(pamh);
    if (passwords) {
        erase(passwords->old); erase(passwords->next);
        passwords->old = strdup(old ? old : "");
        passwords->next = strdup(next);
    }
    return PAM_IGNORE;
}
