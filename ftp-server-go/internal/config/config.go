package config

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/spf13/viper"
)

type LoggerConfig struct {
	Level        string `mapstructure:"level"`
	Console      string `mapstructure:"console"`
	ConsoleLevel string `mapstructure:"console_level"`
	File         string `mapstructure:"file"`
	FileLevel    string `mapstructure:"file_level"`
	MaxSizeMB    int    `mapstructure:"max_size_mb"`
	MaxBackups   int    `mapstructure:"max_backups"`
	AddSource    bool   `mapstructure:"add_source"`
	Color        string `mapstructure:"color"`
}

// Транспорт управляющего соединения. Реализации лежат в
// internal/service/server/<имя>; источник истины по протоколу — engine, поэтому
// транспорт выбирает только способ работать с сокетами.
const (
	TransportStd  = "std"
	TransportGnet = "gnet"
)

type ServerConfig struct {
	Transport   string `mapstructure:"transport"`
	PublicIp    string `mapstructure:"public_ip"`
	Address     string `mapstructure:"address"`
	Port        int    `mapstructure:"port"`
	ReadBuffer  int    `mapstructure:"read_buffer"`
	IdleTimeout int    `mapstructure:"idle_timeout"`
	MaxSessions int    `mapstructure:"max_sessions"`

	// Канал данных: таймауты в секундах и диапазон портов для PASV.
	// PassiveFrom/PassiveTo равны нулю — ядро выбирает ephemeral-порт.
	PassiveFrom       int `mapstructure:"passive_from"`
	PassiveTo         int `mapstructure:"passive_to"`
	DataDialTimeout   int `mapstructure:"data_dial_timeout"`
	DataAcceptTimeout int `mapstructure:"data_accept_timeout"`
	DataIoTimeout     int `mapstructure:"data_io_timeout"`
}

type FilesystemConfig struct {
	Root string `mapstructure:"root"`
}

type User struct {
	Username string `mapstructure:"username"`
	Password string `mapstructure:"password"`
	// Home — каталог внутри filesystem.root, куда учётка попадает после входа.
	// Пустое значение означает общий корень.
	Home string `mapstructure:"home"`
}

type AccountsConfig struct {
	Users []User `mapstructure:"users"`
}

type DatabaseConfig struct {
	Uri string `mapstructure:"uri"`
}

type Config struct {
	Server     ServerConfig     `mapstructure:"server"`
	Logger     LoggerConfig     `mapstructure:"logger"`
	Database   DatabaseConfig   `mapstructure:"database"`
	Accounts   AccountsConfig   `mapstructure:"accounts"`
	Filesystem FilesystemConfig `mapstructure:"filesystem"`
}

// envOverrides связывает ключи конфигурации с переменными окружения.
// AutomaticEnv для этого не годится: он действует на viper.Get, но не на
// Unmarshal, а конфигурация читается именно Unmarshal.
var envOverrides = map[string]string{
	"server.address":       "FTP_ADDRESS",
	"server.port":          "FTP_PORT",
	"server.transport":     "FTP_TRANSPORT",
	"server.public_ip":     "FTP_PUBLIC_IP",
	"server.max_sessions":  "FTP_MAX_SESSIONS",
	"database.uri":         "FTP_DB_URI",
	"filesystem.root":      "FTP_ROOT",
	"logger.level":         "FTP_LOG_LEVEL",
	"logger.file":          "FTP_LOG_FILE",
	"logger.console_level": "FTP_LOG_CONSOLE_LEVEL",
}

func setDefaults(v *viper.Viper) {
	// FTP Server
	v.SetDefault("server.transport", TransportStd)
	v.SetDefault("server.public_ip", "")
	v.SetDefault("server.address", "127.0.0.1")
	v.SetDefault("server.port", 2121)
	v.SetDefault("server.read_buffer", 1024)
	v.SetDefault("server.idle_timeout", 60)
	v.SetDefault("server.max_sessions", 10)
	v.SetDefault("server.passive_from", 0)
	v.SetDefault("server.passive_to", 0)
	v.SetDefault("server.data_dial_timeout", 5)
	v.SetDefault("server.data_accept_timeout", 30)
	v.SetDefault("server.data_io_timeout", 60)

	// Logger
	v.SetDefault("logger.level", "info")
	v.SetDefault("logger.console", "spring")
	v.SetDefault("logger.console_level", "debug")
	v.SetDefault("logger.color", "always")

	// Data
	v.SetDefault("database.uri", "data.db")

	// File
	// Abs, а не Dir: filepath.Dir("./files") — это «.», то есть каталог запуска,
	// и сервер выставлял бы наружу всё рабочее дерево.
	absRoot, err := filepath.Abs("files")
	if err != nil {
		panic(err)
	}
	v.SetDefault("filesystem.root", absRoot)
}

// searchPaths — каталоги, где ищется config.json. Порядок важен: первый
// найденный выигрывает, поэтому системный конфиг старше домашнего, а домашний
// старше локального.
var searchPaths = []string{"/etc/ftp-server-go/", "$HOME/.ftp-server-go", "."}

func LoadConfig() (*Config, error) {
	return loadConfig(searchPaths)
}

// loadConfig вынесён отдельно и принимает пути явно: тесты проверяют конкретный
// каталог, а не то, что за конфиг лежит в $HOME машины разработчика.
func loadConfig(paths []string) (*Config, error) {
	v := viper.New()
	v.SetConfigType("json")
	v.SetConfigName("config")

	for _, p := range paths {
		v.AddConfigPath(p)
	}

	setDefaults(v)
	for key, env := range envOverrides {
		if err := v.BindEnv(key, env); err != nil {
			return nil, fmt.Errorf("bind %s to %s: %w", key, env, err)
		}
	}

	// Файл конфигурации необязателен: все значения имеют дефолты, а окружение
	// привязано. Отсутствующий config.json — нормальный сценарий первого запуска.
	if err := v.ReadInConfig(); err != nil {
		var notFound viper.ConfigFileNotFoundError
		if !errors.As(err, &notFound) {
			return nil, fmt.Errorf("read config: %w", err)
		}
	}

	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("unmarshal config: %w", err)
	}

	return &cfg, nil
}
