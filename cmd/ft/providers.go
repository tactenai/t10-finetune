package main

// Provider adapters register themselves on import.
import (
	_ "t10-finetune/internal/harness" // installs session verification in the quality pass
	_ "t10-finetune/internal/providers/fake"
	_ "t10-finetune/internal/providers/river"
)
