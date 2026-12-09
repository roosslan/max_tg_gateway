package main

import (
	"fmt"
	"github.com/pelletier/go-toml/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type Config struct {
	Max struct {
		Token   string
		OwnerID any `toml:"owner_id"`
	} `toml:"max"`
	Telegram struct {
		On    any
		Token string
	} `toml:"telegram"`
	Routes map[string]any `toml:"tg_to_max"`
}

func scalar(v any) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}
func (c Config) enabled() bool {
	s := strings.ToLower(scalar(c.Telegram.On))
	return s == "yes" || s == "true" || s == "1"
}
func loadConfig(path string) (Config, error) {
	var c Config
	b, e := os.ReadFile(path)
	if e != nil {
		return c, fmt.Errorf("чтение конфигурации: %w", e)
	}
	if e = toml.Unmarshal(b, &c); e != nil {
		return c, fmt.Errorf("разбор TOML: %w", e)
	}
	c.Max.Token = strings.TrimSpace(c.Max.Token)
	c.Telegram.Token = strings.TrimSpace(c.Telegram.Token)
	if c.Max.Token == "" {
		return c, fmt.Errorf("не задан токен MAX")
	}
	if id := scalar(c.Max.OwnerID); id != "" {
		if _, e = strconv.ParseInt(id, 10, 64); e != nil {
			return c, fmt.Errorf("некорректный owner_id")
		}
	}
	if c.enabled() && (c.Telegram.Token == "" || len(c.Routes) == 0) {
		return c, fmt.Errorf("для Telegram необходимы токен и таблица tg_to_max")
	}
	for k, v := range c.Routes {
		if _, e = strconv.ParseInt(k, 10, 64); e != nil {
			return c, fmt.Errorf("некорректный ID Telegram")
		}
		if _, e = strconv.ParseInt(scalar(v), 10, 64); e != nil {
			return c, fmt.Errorf("некорректный ID MAX")
		}
	}
	return c, nil
}
func defaultConfigPath() string {
	exe, e := os.Executable()
	if e != nil {
		return "ini.toml"
	}
	return filepath.Join(filepath.Dir(exe), "ini.toml")
}
