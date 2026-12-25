#!/bin/sh
set -e

# rpm passes 0 when the package is removed, deb passes "remove". An upgrade keeps the service.
case "$1" in
  0 | remove)
    if [ -d /run/systemd/system ]; then
      systemctl disable --now kapi.service || true
    fi
    ;;
  *) ;;
esac
