package config

import (
	"fmt"
	"math"
	"time"

	"github.com/go-playground/validator/v10"
	"github.com/ilyakaznacheev/cleanenv"
)

type ResilienceConfig struct {
	MaxAttempts          int           `env:"PUSH_RETRY_MAX_ATTEMPTS" env-default:"3" validate:"gt=0"`
	Initial              time.Duration `env:"PUSH_BACKOFF_INITIAL" env-default:"100ms" validate:"gt=0"`
	Max                  time.Duration `env:"PUSH_BACKOFF_MAX" env-default:"2s" validate:"gtefield=Initial"`
	Multiplier           float64       `env:"PUSH_BACKOFF_MULTIPLIER" env-default:"2.0" validate:"gte=1"`
	Jitter               float64       `env:"PUSH_BACKOFF_JITTER" env-default:"0.2" validate:"gt=0,lte=1"`
	PushAttemptTimeout   time.Duration `env:"PUSH_ATTEMPT_TIMEOUT" env-default:"200ms" validate:"gt=0"`
	BrokerAttemptTimeout time.Duration `env:"BROKER_ATTEMPT_TIMEOUT" env-default:"1s" validate:"gt=0"`
	RateLimitRPS         float64       `env:"PUSH_RATE_LIMIT_RPS" env-default:"20" validate:"gt=0"`
	RateLimitBurst       int           `env:"PUSH_RATE_LIMIT_BURST" env-default:"40" validate:"gt=0"`
	FailureThreshold     int           `env:"PUSH_BREAKER_FAILURE_THRESHOLD" env-default:"5" validate:"gt=0"`
	OpenTimeout          time.Duration `env:"PUSH_BREAKER_OPEN_TIMEOUT" env-default:"10s" validate:"gt=0"`
	SuccessThreshold     int           `env:"PUSH_BREAKER_SUCCESS_THRESHOLD" env-default:"2" validate:"gt=0"`
}

func loadResilience(validate *validator.Validate) (ResilienceConfig, error) {
	var cfg ResilienceConfig
	if err := cleanenv.ReadEnv(&cfg); err != nil {
		return ResilienceConfig{}, err
	}
	if err := validate.Struct(cfg); err != nil {
		return ResilienceConfig{}, err
	}
	for name, value := range map[string]float64{
		"PUSH_BACKOFF_MULTIPLIER": cfg.Multiplier, "PUSH_BACKOFF_JITTER": cfg.Jitter, "PUSH_RATE_LIMIT_RPS": cfg.RateLimitRPS,
	} {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return ResilienceConfig{}, fmt.Errorf("%s must be finite", name)
		}
	}
	return cfg, nil
}
