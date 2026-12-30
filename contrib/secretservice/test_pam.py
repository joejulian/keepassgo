#!/usr/bin/env python3
"""Exercise PAM hooks with a private PAM configuration and fake passwords."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


MOCK_MODULE = r'''
#define _GNU_SOURCE
#include <security/pam_modules.h>
#include <security/pam_ext.h>
#include <string.h>
PAM_EXTERN int pam_sm_authenticate(pam_handle_t *pamh, int flags, int argc, const char **argv) {
    (void)flags; (void)argc; (void)argv;
    const char *token = NULL;
    int result = pam_get_authtok(pamh, PAM_AUTHTOK, &token, NULL);
    if (result != PAM_SUCCESS) return result;
    return token && !strcmp(token, "Ocean-11") ? PAM_SUCCESS : PAM_AUTH_ERR;
}
PAM_EXTERN int pam_sm_setcred(pam_handle_t *pamh, int flags, int argc, const char **argv) {
    (void)pamh; (void)flags; (void)argc; (void)argv;
    return PAM_SUCCESS;
}
PAM_EXTERN int pam_sm_chauthtok(pam_handle_t *pamh, int flags, int argc, const char **argv) {
    if (flags & PAM_PRELIM_CHECK) return pam_set_item(pamh, PAM_OLDAUTHTOK, "Ocean-11");
    int result = pam_set_item(pamh, PAM_AUTHTOK, "Ocean-13");
    if (result != PAM_SUCCESS) return result;
    return argc && !strcmp(argv[0], "fail") ? PAM_AUTHTOK_ERR : PAM_SUCCESS;
}
'''

DRIVER = r'''
#define _GNU_SOURCE
#include <security/pam_appl.h>
#include <pwd.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
static int converse(int count, const struct pam_message **messages,
                    struct pam_response **response, void *context) {
    struct pam_response *answers = calloc((size_t)count, sizeof(*answers));
    if (!answers) return PAM_BUF_ERR;
    for (int i = 0; i < count; i++)
        if (messages[i]->msg_style == PAM_PROMPT_ECHO_OFF) answers[i].resp = strdup(context);
    *response = answers;
    return PAM_SUCCESS;
}
int main(int argc, char **argv) {
    if (argc != 3) return 2;
    const char *password = !strcmp(argv[2], "bad") ? "Benedict" : "Ocean-11";
    struct pam_conv conversation = {converse, (void *)password};
    pam_handle_t *pamh = NULL;
    int result = pam_start_confdir("heist", getpwuid(getuid())->pw_name, &conversation, argv[1], &pamh);
    if (result == PAM_SUCCESS && !strcmp(argv[2], "password")) result = pam_chauthtok(pamh, 0);
    else if (result == PAM_SUCCESS) {
        result = pam_authenticate(pamh, 0);
        if (result == PAM_SUCCESS) result = pam_acct_mgmt(pamh, 0);
        if (result == PAM_SUCCESS) result = pam_open_session(pamh, 0);
        if (result == PAM_SUCCESS) result = pam_close_session(pamh, 0);
    }
    if (pamh) pam_end(pamh, result);
    return result == PAM_SUCCESS ? 0 : 1;
}
'''

HELPER = '''
import json
from pathlib import Path
import struct
import sys
action = sys.argv[1]
def read():
    size = struct.unpack("!I", sys.stdin.buffer.read(4))[0]
    return sys.stdin.buffer.read(size)
event = {"action": action}
if action == "pam-unlock":
    event["matches"] = read() == b"Ocean-11"
elif action == "pam-rekey":
    event["matches"] = read() == b"Ocean-11" and read() == b"Ocean-13"
path = Path(__file__).with_name("events.json")
with path.open("a") as stream:
    stream.write(json.dumps(event) + "\\n")
if Path(__file__).with_name("fail-helper").exists():
    raise SystemExit(1)
'''


class PAMTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.temporary = tempfile.TemporaryDirectory(prefix="oceans-pam-", dir=os.environ.get("KEEPASSGO_TEST_TMPDIR"))
        cls.addClassCleanup(cls.temporary.cleanup)
        cls.work = Path(cls.temporary.name)
        source = Path(__file__).resolve().parent
        (cls.work / "helper.py").write_text(HELPER)
        (cls.work / "mock.c").write_text(MOCK_MODULE)
        (cls.work / "driver.c").write_text(DRIVER)
        flags = ["cc", "-std=c11", "-Wall", "-Wextra", "-Werror", "-O2"]
        commands = [
            flags + ["-fPIC", "-shared", '-DCREDENTIAL_HELPER="' + str(cls.work / "helper.py") + '"',
                     "-o", str(cls.work / "pam_keepassgo.so"), str(source / "pam_keepassgo.c"), "-lpam"],
            flags + ["-fPIC", "-shared", "-o", str(cls.work / "mock.so"), str(cls.work / "mock.c"), "-lpam"],
            flags + ["-o", str(cls.work / "driver"), str(cls.work / "driver.c"), "-lpam"],
        ]
        for command in commands:
            subprocess.run(command, check=True, capture_output=True)

    def setUp(self):
        for name in ("events.json", "fail-helper"):
            path = self.work / name
            if path.exists():
                path.unlink()
        self.configure()

    def configure(self, fail_password=False):
        own = str(self.work / "pam_keepassgo.so")
        mock = str(self.work / "mock.so")
        (self.work / "heist").write_text(
            "auth required " + mock + "\n"
            "auth optional " + own + "\n"
            "account required pam_permit.so\n"
            "session required pam_permit.so\n"
            "session optional " + own + "\n"
            "password required " + mock + (" fail" if fail_password else "") + "\n"
            "password optional " + own + "\n"
        )

    def run_pam(self, action):
        result = subprocess.run([str(self.work / "driver"), str(self.work), action], capture_output=True, timeout=15)
        events = self.work / "events.json"
        return result.returncode, [json.loads(line) for line in events.read_text().splitlines()] if events.exists() else []

    def test_successful_login_unlocks_then_logout_checks_lock(self):
        status, events = self.run_pam("login")
        self.assertEqual(status, 0)
        self.assertEqual(events, [{"action": "pam-unlock", "matches": True}, {"action": "pam-lock"}])

    def test_failed_login_does_not_release_keys(self):
        status, events = self.run_pam("bad")
        self.assertNotEqual(status, 0)
        self.assertEqual(events, [])

    def test_password_change_rekeys_only_after_success(self):
        status, events = self.run_pam("password")
        self.assertEqual(status, 0)
        self.assertEqual(events, [{"action": "pam-rekey", "matches": True}])

    def test_failed_password_change_does_not_rekey(self):
        self.configure(fail_password=True)
        status, events = self.run_pam("password")
        self.assertNotEqual(status, 0)
        self.assertEqual(events, [])

    def test_unavailable_credentials_do_not_block_login(self):
        (self.work / "fail-helper").touch()
        status, events = self.run_pam("login")
        self.assertEqual(status, 0)
        self.assertEqual(len(events), 2)


if __name__ == "__main__":
    unittest.main()
