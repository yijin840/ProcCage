package main

import (
	"ProcCage/internal/wfpguard"
	"fmt"
	"os"
	"strconv"
)

func main() {
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: guard_probe <install|check|remove> <exe> <port>")
		os.Exit(2)
	}
	p, err := strconv.Atoi(os.Args[3])
	if err != nil || p < 1 || p > 65535 {
		fmt.Fprintln(os.Stderr, "invalid port")
		os.Exit(2)
	}
	g, err := wfpguard.New(os.Args[2], uint16(p))
	if err == nil {
		switch os.Args[1] {
		case "install":
			err = g.Install()
		case "check":
			err = g.CheckRules()
		case "remove":
			err = g.Remove()
		default:
			err = fmt.Errorf("invalid action")
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("guard operation succeeded:", os.Args[1])
}
