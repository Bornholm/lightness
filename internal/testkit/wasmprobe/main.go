// Command wasmprobe is a small WASI program for the tests of the shell: it
// does what a module a user brings could do, on demand.
//
//	wasmprobe write PATH TEXT   writes TEXT to PATH
//	wasmprobe cat PATH          prints the content of PATH
//	wasmprobe upper             prints its standard input in upper case
//	wasmprobe args A B...       prints its arguments, one per line
//	wasmprobe dial ADDRESS      tries to open a TCP connection
//	wasmprobe spin              computes without end, with no system call
//	wasmprobe exit N            ends with the status N
//
// Build it with make probe.
package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "wasmprobe: missing command")
		os.Exit(2)
	}

	var err error

	switch args := os.Args[2:]; os.Args[1] {
	case "write":
		err = os.WriteFile(args[0], []byte(args[1]), 0o644)
	case "cat":
		var content []byte
		if content, err = os.ReadFile(args[0]); err == nil {
			_, err = os.Stdout.Write(content)
		}
	case "upper":
		var input []byte
		if input, err = io.ReadAll(os.Stdin); err == nil {
			fmt.Print(strings.ToUpper(string(input)))
		}
	case "env":
		fmt.Println(os.Getenv(args[0]))
	case "args":
		fmt.Println(strings.Join(args, "\n"))
	case "dial":
		var conn net.Conn
		if conn, err = net.Dial("tcp", args[0]); err == nil {
			_ = conn.Close()
		}
	case "spin":
		for n := 0; ; n++ {
			_ = n
		}
	case "exit":
		code, _ := strconv.Atoi(args[0])
		os.Exit(code)
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, "wasmprobe:", err)
		os.Exit(1)
	}
}
