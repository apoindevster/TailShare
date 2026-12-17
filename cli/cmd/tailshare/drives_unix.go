//go:build linux || darwin

package main

func drives() directory { return directory{files: []string{"/"}} }

func daemonOptions(args []string) bool { return len(args) == 0 }
