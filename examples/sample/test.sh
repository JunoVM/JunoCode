#!/bin/sh
# Copyright 2026, Dario Casalinuovo.
# SPDX-License-Identifier: LGPL-2.1-or-later
cd "$(dirname "$0")"
fail=0
check() {
	got=$(sh stats.sh "$1")
	if [ "$got" = "$2" ]; then echo "ok   $1"; else echo "FAIL $1: got '$got', want '$2'"; fail=1; fi
}
printf '1\n2\n3\n4\n' > /tmp/stats-a.txt
printf '5\n' > /tmp/stats-b.txt
: > /tmp/stats-c.txt
check /tmp/stats-a.txt "count=4 sum=10 mean=2.5"
check /tmp/stats-b.txt "count=1 sum=5 mean=5"
check /tmp/stats-c.txt "count=0 sum=0 mean=0"
exit $fail
