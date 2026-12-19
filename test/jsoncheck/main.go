// Command jsoncheck exits 0 iff every file argument parses as JSON.
// Used by test/smoke.sh to verify --dump output is valid (pretty) JSON.
package main

import (
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: jsoncheck FILE...")
		os.Exit(2)
	}
	for _, f := range os.Args[1:] {
		b, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if !json.Valid(b) {
			fmt.Fprintf(os.Stderr, "%s: invalid JSON\n", f)
			os.Exit(1)
		}
	}
}
