// Command dishop snapshots the setup of an Arch-based system (packages,
// dotfiles, system configuration and secrets) into a single .hop file and
// restores it on another Arch-based distribution.
package main

import (
	"fmt"
	"os"
)

const version = "0.1.0"

const usageText = `dishop - hop between Arch-based distros without losing your setup

Usage:
  dishop save    [options]          snapshot this system into a .hop file
  dishop restore [options] [FILE]   restore a .hop file on this system
  dishop info    [options] FILE     show what a .hop file contains
  dishop version                    print the version

Run "dishop <command> -h" to see the options of a command.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usageText)
		os.Exit(2)
	}

	var err error
	switch os.Args[1] {
	case "save":
		err = cmdSave(os.Args[2:])
	case "restore":
		err = cmdRestore(os.Args[2:])
	case "info":
		err = cmdInfo(os.Args[2:])
	case "version", "--version", "-V":
		fmt.Println("dishop", version)
	case "help", "-h", "--help":
		fmt.Print(usageText)
	case helperCollect:
		err = helperCollectSystem(os.Args[2:])
	case helperApply:
		err = helperApplySystem(os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "dishop: unknown command %q\n\n%s", os.Args[1], usageText)
		os.Exit(2)
	}

	if err != nil {
		fail(err.Error())
		os.Exit(1)
	}
}
