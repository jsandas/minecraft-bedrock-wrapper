// Command fakeserver provides a controllable stand-in for the Bedrock process.
package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"
)

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "ready":
			fmt.Println("Server started")
		case line == "say hello":
			fmt.Println("stdout: say hello")
			fmt.Fprintln(os.Stderr, "stderr: say hello")
		case strings.HasPrefix(line, "join "):
			name := strings.TrimPrefix(line, "join ")
			fmt.Printf("[2025-07-15 03:40:12:123 INFO] Player connected: %s, xuid: 1001\n", name)
		case strings.HasPrefix(line, "leave "):
			name := strings.TrimPrefix(line, "leave ")
			fmt.Printf("[2025-07-15 03:45:00:456 INFO] Player disconnected: %s, xuid: 1001\n", name)
		case line == "stop":
			return
		case line == "fail":
			os.Exit(7)
		}
	}
	if err := scanner.Err(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
