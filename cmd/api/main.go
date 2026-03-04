package main

import (
	"log"

	"github.com/joho/godotenv"

	"taxi-ai-backend/internal/app"
	"taxi-ai-backend/internal/config"
)

func main() {
	_ = godotenv.Load()

	cfg := config.DefaultConfig()
	application, err := app.New(cfg)
	if err != nil {
		log.Fatal("Failed to start server:", err)
	}
	if err := application.Run(); err != nil {
		log.Fatal("Server stopped:", err)
	}
}
