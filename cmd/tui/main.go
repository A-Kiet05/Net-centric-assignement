package main

import (
	"log"

	"mangahub/internal/config"
	"mangahub/internal/tui"
)

func main() {
	cfg := config.Load()
	if err := tui.Run(cfg); err != nil {
		log.Fatalf("TUI error: %v", err)
	}
}
