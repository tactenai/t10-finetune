// Command ft is the t10-finetune CLI: curate training data, fine-tune on
// hosted providers, evaluate, and record results.
package main

import (
	"fmt"
	"os"
)

func main() {
	cmd, err := newRootCmd().ExecuteC()
	if cmd != nil {
		indexArtifacts(cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
