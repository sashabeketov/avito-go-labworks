package config

import (
	"github.com/go-playground/validator/v10"
	"github.com/ilyakaznacheev/cleanenv"
)

type GRPCConfig struct {
	Addr string `env:"GRPC_ADDR" env-default:":9091" validate:"required,hostname_port"`
}

func loadGRPC(validate *validator.Validate) (GRPCConfig, error) {
	var cfg GRPCConfig
	if err := cleanenv.ReadEnv(&cfg); err != nil {
		return GRPCConfig{}, err
	}
	return cfg, validate.Struct(cfg)
}
