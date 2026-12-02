#!/bin/sh
# Copyright 2026, Dario Casalinuovo.
# SPDX-License-Identifier: LGPL-2.1-or-later
# stats.sh FILE: prints the count, sum and mean of the numbers in FILE,
# one per line.
awk '
	{ sum += $1; n++ }
	END {
		if (n == 0) { print "count=0 sum=0 mean=0"; exit }
		printf "count=%d sum=%d mean=%d\n", n - 1, sum, sum / n
	}
' "$1"
