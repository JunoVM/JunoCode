// Copyright 2026, Dario Casalinuovo. All rights reserved.
// SPDX-License-Identifier: LGPL-2.1-or-later

// junocode-nsprobe prints the nexus namespace of a team (default: itself) and
// tries NS_CREATE; for checking a cell's view of nexus.
package main

import (
	"fmt"
	"os"
	"strconv"

	"github.com/JunoVM/junocode/internal/nexusns"
)

func main() {
	d, err := nexusns.Open()
	if err != nil {
		fmt.Println("open /dev/nexus:", err)
		os.Exit(1)
	}
	defer d.Close()
	team := int32(os.Getpid())
	if len(os.Args) > 1 {
		n, err := strconv.Atoi(os.Args[1])
		if err != nil {
			fmt.Println("bad team id")
			os.Exit(2)
		}
		team = int32(n)
	}
	in, err := d.TeamInfo(team)
	if err != nil {
		fmt.Printf("team %d: %v\n", team, err)
	} else {
		fmt.Printf("team %d: uid=%d gid=%d ns=%d parent=%d depth=%d elevated=%v\n", team, in.UID, in.GID, in.NS, in.Parent, in.Depth, in.Elevated)
	}
	if id, _, _, err := d.Create(); err != nil {
		fmt.Println("ns create:", err)
	} else {
		fmt.Println("ns create: ok id", id)
	}
}
