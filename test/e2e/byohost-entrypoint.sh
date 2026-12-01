#!/bin/sh

# Copyright 2026 Platform9, Inc. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# No `set -e`: a failed cgroup step must never stop the container before
# systemd starts, or every later `docker exec` fails with "container is not running".

# systemd can't enable cgroup v2 controllers while a process sits in the root
# cgroup, and `docker exec` puts processes there, so enable them up front.
cg=/sys/fs/cgroup

# Prints the controllers available to this cgroup that are not enabled for its children yet.
missing_controllers() {
  for c in $(cat "$cg/cgroup.controllers"); do
    grep -qw "$c" "$cg/cgroup.subtree_control" || printf '%s ' "$c"
  done
}

if [ -f "$cg/cgroup.controllers" ]; then
  mkdir -p "$cg/init.scope"
  i=0
  while [ -n "$(missing_controllers)" ] && [ "$i" -lt 10 ]; do
    [ "$i" -gt 0 ] && sleep 1
    i=$((i + 1))
    # Move every process out of the root cgroup: this shell, plus any
    # `docker exec` (e.g. the inotify sysctl) that raced in after start.
    for p in $(cat "$cg/cgroup.procs"); do
      echo "$p" > "$cg/init.scope/cgroup.procs" 2>/dev/null
    done
    # One controller per write: a write listing several is all-or-nothing, so a
    # single controller the kernel refuses would otherwise block all the others.
    for c in $(missing_controllers); do
      echo "+$c" > "$cg/cgroup.subtree_control" 2>/dev/null
    done
  done
  missing=$(missing_controllers)
  [ -n "$missing" ] && echo "byohost-entrypoint: could not enable cgroup controllers: $missing" >&2
fi

exec /sbin/init
