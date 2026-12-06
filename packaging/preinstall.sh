#!/bin/sh
# Create the unprivileged system user the tuskd service runs as.
# Does not enable or start the service.
set -e
if ! getent passwd tusk >/dev/null 2>&1; then
    useradd --system --user-group --home-dir /var/lib/tusk --no-create-home \
        --shell /usr/sbin/nologin --comment "Tusk rules daemon" tusk
fi
