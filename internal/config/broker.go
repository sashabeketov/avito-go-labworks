package config

import (
	"errors"
	"strings"
	"time"

	"github.com/go-playground/validator/v10"
	"github.com/ilyakaznacheev/cleanenv"
)

type BrokerConfig struct {
	Brokers          []string      `env:"BROKER_BROKERS" env-required:"true" validate:"required,min=1,dive,required,hostname_port"`
	EventsTopic      string        `env:"TRIP_EVENTS_TOPIC" env-default:"trip.events.v1" validate:"required"`
	CommandsTopic    string        `env:"TRIP_COMMANDS_TOPIC" env-default:"trip.commands.v1" validate:"required"`
	DLQTopic         string        `env:"TRIP_COMMANDS_DLQ_TOPIC" env-default:"trip.commands.v1.dlq" validate:"required"`
	Group            string        `env:"CONSUMER_GROUP" env-default:"trip-service" validate:"required"`
	RequestTimeout   time.Duration `env:"BROKER_REQUEST_TIMEOUT" env-default:"3s" validate:"gt=0"`
	PartitionWorkers int           `env:"CONSUMER_PARTITION_WORKERS" env-default:"4" validate:"gt=0,lte=64"`
	CommandTimeout   time.Duration `env:"CONSUMER_COMMAND_TIMEOUT" env-default:"15s" validate:"gt=0"`
	RecoveryInterval time.Duration `env:"BROKER_RECOVERY_INTERVAL" env-default:"1s" validate:"gt=0"`
	LagInterval      time.Duration `env:"CONSUMER_LAG_INTERVAL" env-default:"5s" validate:"gt=0"`
}

func loadBroker(validate *validator.Validate) (BrokerConfig, error) {
	var cfg BrokerConfig
	if err := cleanenv.ReadEnv(&cfg); err != nil {
		return BrokerConfig{}, err
	}
	for i, broker := range cfg.Brokers {
		cfg.Brokers[i] = strings.TrimSpace(broker)
	}
	if err := validate.Struct(cfg); err != nil {
		return BrokerConfig{}, err
	}
	if cfg.CommandsTopic == cfg.DLQTopic || cfg.CommandsTopic == cfg.EventsTopic || cfg.EventsTopic == cfg.DLQTopic {
		return BrokerConfig{}, errors.New("trip event, command and DLQ topics must be distinct")
	}
	return cfg, nil
}
