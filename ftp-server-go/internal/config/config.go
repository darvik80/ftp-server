package config

import (
	"path/filepath"

	"github.com/spf13/viper"
)

type LoggerConfig struct {
	Level        string `json:"level"`
	Console      string `json:"console"`
	ConsoleLevel string `json:"console_level"`
	File         string `json:"file"`
	FileLevel    string `json:"file_level"`
	MaxSizeMB    int    `json:"max_size_mb"`
	MaxBackups   int    `json:"max_backups"`
	AddSource    bool   `json:"add_source"`
	Color        string `json:"color"`
}

type ServerConfig struct {
	PublicIp    string `json:"public_ip" mapstructure:"public_ip"`
	Address     string `json:"address" mapstructure:"address"`
	Port        int    `json:"port" mapstructure:"port"`
	ReadBuffer  int    `json:"read_buffer" mapstructure:"read_buffer"`
	IdleTimeout int    `json:"idle_timeout" mapstructure:"idle_timeout"`
	MaxSessions int    `json:"max_sessions" mapstructure:"max_sessions"`

	// Канал данных: таймауты в секундах и диапазон портов для PASV.
	// PassiveFrom/PassiveTo равны нулю — ядро выбирает ephemeral-порт.
	PassiveFrom       int `json:"passive_from" mapstructure:"passive_from"`
	PassiveTo         int `json:"passive_to" mapstructure:"passive_to"`
	DataDialTimeout   int `json:"data_dial_timeout" mapstructure:"data_dial_timeout"`
	DataAcceptTimeout int `json:"data_accept_timeout" mapstructure:"data_accept_timeout"`
	DataIoTimeout     int `json:"data_io_timeout" mapstructure:"data_io_timeout"`
}

type FilesystemConfig struct {
	Root string `json:"root"`
}

type User struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type AccountsConfig struct {
	Users []User `json:"users"`
}

type DatabaseConfig struct {
	Uri string `json:"db_uri"`
}

type Config struct {
	Server     ServerConfig     `json:"server"`
	Logger     LoggerConfig     `json:"logger"`
	Database   DatabaseConfig   `json:"database"`
	Accounts   AccountsConfig   `json:"accounts"`
	Filesystem FilesystemConfig `json:"filesystem"`
}

func setDefaults() {
	// FTP Server
	viper.SetDefault("server.public_ip", "")
	viper.SetDefault("server.address", "127.0.0.1")
	viper.SetDefault("server.port", 2121)
	viper.SetDefault("server.read_buffer", 1024)
	viper.SetDefault("server.idle_timeout", 60)
	viper.SetDefault("server.max_sessions", 10)
	viper.SetDefault("server.passive_from", 0)
	viper.SetDefault("server.passive_to", 0)
	viper.SetDefault("server.data_dial_timeout", 5)
	viper.SetDefault("server.data_accept_timeout", 30)
	viper.SetDefault("server.data_io_timeout", 60)

	// Logger
	viper.SetDefault("logger.level", "info")
	viper.SetDefault("logger.console", "spring")
	viper.SetDefault("logger.console_level", "debug")
	viper.SetDefault("logger.color", "always")

	// Data
	viper.SetDefault("database.uri", "data.db")

	// File
	absRoot, err := filepath.Abs(filepath.Dir("./files"))
	if err != nil {
		panic(err)
	}
	viper.SetDefault("filesystem.root", absRoot)
}

func LoadConfig() (*Config, error) {
	viper.SetConfigType("json")
	viper.SetConfigName("config")

	// Add search paths to find the file
	viper.AddConfigPath("/etc/ftp-server-go/")
	viper.AddConfigPath("$HOME/.ftp-server-go")
	viper.AddConfigPath(".")

	setDefaults()
	// Find and read the config file
	if err := viper.ReadInConfig(); err != nil {
		return nil, err
	}

	var cfg Config
	if err := viper.Unmarshal(&cfg); err != nil {
		return nil, err
	}

	return &cfg, nil
}
