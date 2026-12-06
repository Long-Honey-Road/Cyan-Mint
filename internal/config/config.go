package config

import (
	"errors"
	"fmt"
	"os"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/secret"
	"github.com/Long-Honey-Road/Go-loom/model/openai"
	"github.com/caarlos0/env/v11"
	"github.com/joho/godotenv"
)

type Config struct {
	CodeMode    bool          `env:"CYAN_MINT_CODE_MODE" envDefault:"true"`
	Directory   string        `env:"CYAN_MINT_CONFIG_DIR"`
	Socket      string        `env:"CYAN_MINT_SOCKET"`
	BaseURL     secret.Secret `env:"LLM_BASE_URL,required"`
	Model       string        `env:"LLM_MODEL,required"`
	APIKey      secret.Secret `env:"LLM_API_KEY" envDefault:"ollama"`
	Effort      string        `env:"LLM_REASONING_EFFORT"`
	Tempurature *float64      `env:"TEMPURATURE"`
}

func Load() (Config, error) {
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return Config{}, fmt.Errorf("load .env: %w", err)
	}
	cfg, err := env.ParseAs[Config]()
	if err != nil {
		return Config{}, fmt.Errorf("config: %w", err)
	}
	return cfg, nil
}

func (c Config) OpenAI() openai.Config {
	return openai.Config{
		BaseURL:         c.BaseURL.Reveal(),
		Model:           c.Model,
		APIKey:          c.APIKey.Reveal(),
		ReasoningEffort: c.Effort,
		Temperature:     c.Tempurature,
	}
}
