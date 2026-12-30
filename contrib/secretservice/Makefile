CC ?= cc
PYTHON ?= /usr/bin/python3
CFLAGS ?= -O2 -Wall -Wextra -Werror -fstack-protector-strong -D_FORTIFY_SOURCE=3
LDFLAGS ?= -Wl,-z,relro,-z,now

.PHONY: all test install
all: build/pam_keepassgo.so build/keepassgo-credentials-authenticate

build:
	mkdir -p build

build/pam_keepassgo.so: pam_keepassgo.c | build
	$(CC) $(CFLAGS) -std=c11 -fPIC -shared $(LDFLAGS) -o $@ $< -lpam

build/keepassgo-credentials-authenticate: credential-authenticate.c | build
	$(CC) $(CFLAGS) -std=c11 $(LDFLAGS) -o $@ $< -lpam

test:
	PYTHONDONTWRITEBYTECODE=1 $(PYTHON) -W error::ResourceWarning -m unittest discover -p 'test_*.py' -v
	dbus-run-session -- env PYTHONDONTWRITEBYTECODE=1 $(PYTHON) -W error::ResourceWarning test_secret_service.py

install: all
	install -d -m 755 /usr/local/lib/keepassgo-secretservice /usr/local/lib/security /usr/local/libexec /usr/local/bin
	install -m 644 secretservice-bridge.py credential_store.py install_pam.py /usr/local/lib/keepassgo-secretservice/
	install -m 755 credential_store.py /usr/local/lib/keepassgo-secretservice/credential_store.py
	install -m 755 build/pam_keepassgo.so /usr/local/lib/security/
	install -m 755 build/keepassgo-credentials-authenticate /usr/local/libexec/
	install -m 755 credential_store.py /usr/local/bin/keepassgo-credentials
	/usr/bin/python3 -I /usr/local/lib/keepassgo-secretservice/install_pam.py
