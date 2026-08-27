package main

import (
	"context"
	"fmt"
	"os"

	"github.com/ChayaLyes/crashguard-project/internal/scanner"
)

func main() {
	fmt.Println("🚀 Démarrage du scan CrashGuard...")
	if err := scanner.Run(context.Background()); err != nil {
		fmt.Fprintf(os.Stderr, "❌ Erreur scan: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("✅ Scan terminé avec succès.")
}
