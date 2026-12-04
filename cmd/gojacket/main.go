//go:build windows

// Command gojacket runs a JAR as a Windows service.
package main

import (
	"fmt"
	"os"
)

const usage = `usage:
  gojacket install   --name <name> --jar <path>
  gojacket start     <name>
  gojacket stop      <name>
  gojacket restart   <name>
  gojacket status    <name>
  gojacket uninstall <name>`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}

	switch os.Args[1] {
	case "install", "start", "stop", "restart", "status", "uninstall":
		fmt.Fprintf(os.Stderr, "%s: not implemented\n", os.Args[1])
		os.Exit(1)
	case "-h", "--help", "help":
		fmt.Println(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s\n", os.Args[1], usage)
		os.Exit(2)
	}
}
