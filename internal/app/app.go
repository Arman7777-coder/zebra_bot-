package app

import (
	"log"

	"github.com/gin-gonic/gin"

	"taxi-ai-backend/internal/config"
	"taxi-ai-backend/internal/db"
	"taxi-ai-backend/internal/handlers"
	"taxi-ai-backend/internal/storage"
	"taxi-ai-backend/migrations"
)

type App struct {
	Config config.Config
	Router *gin.Engine
}

func New(cfg config.Config) (*App, error) {
	warnings, err := ValidateConfig(cfg)
	for _, warning := range warnings {
		log.Printf("config warning: %s", warning)
	}
	if err != nil {
		return nil, err
	}

	store, err := db.New(cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}
	if err := migrations.Apply(store.DB); err != nil {
		return nil, err
	}

	redisStore := storage.NewRedis(cfg.RedisURL)

	sttClient, err := buildSTT(cfg)
	if err != nil {
		return nil, err
	}

	llmClient, err := buildLLM(cfg)
	if err != nil {
		return nil, err
	}

	taxiClient, err := buildTaxi(cfg)
	if err != nil {
		return nil, err
	}

	mapClient, err := buildMaps(cfg)
	if err != nil {
		log.Printf("Maps disabled: %v", err)
		mapClient = nil
	}

	router := gin.Default()
	handler := handlers.New(cfg, store, redisStore.Client, sttClient, llmClient, taxiClient, mapClient)
	handler.RegisterRoutes(router)

	return &App{Config: cfg, Router: router}, nil
}

func (a *App) Run() error {
	log.Printf("Taxi AI Server starting on port %s", a.Config.Port)
	return a.Router.Run(":" + a.Config.Port)
}
