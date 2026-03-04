package storage

import (
	"context"
	"log"

	"github.com/redis/go-redis/v9"
)

type Redis struct {
	Client *redis.Client
}

func NewRedis(url string) *Redis {
	client := redis.NewClient(&redis.Options{
		Addr:     url,
		Password: "",
		DB:       0,
	})

	ctx := context.Background()
	if err := client.Ping(ctx).Err(); err != nil {
		log.Println("⚠️ Redis not available:", err)
	} else {
		log.Println("✅ Redis connected")
	}

	return &Redis{Client: client}
}
