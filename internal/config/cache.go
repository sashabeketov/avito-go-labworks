package config

import (
	"time"

	"github.com/go-playground/validator/v10"
	"github.com/ilyakaznacheev/cleanenv"
)

type CacheConfig struct {
	TTL             time.Duration `env:"CACHE_TTL" env-default:"30s" validate:"gt=0"`
	MaxEntries      int           `env:"CACHE_MAX_ENTRIES" env-default:"10000" validate:"gt=0"`
	Shards          int           `env:"CACHE_SHARDS" env-default:"16" validate:"gt=0,ltefield=MaxEntries"`
	CleanupInterval time.Duration `env:"CACHE_CLEANUP_INTERVAL" env-default:"5s" validate:"gt=0"`
}

func loadCache(validate *validator.Validate) (CacheConfig, error) {
	var cfg CacheConfig
	if err := cleanenv.ReadEnv(&cfg); err != nil {
		return CacheConfig{}, err
	}
	return cfg, validate.Struct(cfg)
}
