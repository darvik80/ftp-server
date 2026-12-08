package config

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLoadConfigWithoutFile: запуск без config.json законен — иначе свежий клон
// не поднимается вовсе, а ошибку «файл не найден» невозможно отличить от
// битого конфига.
func TestLoadConfigWithoutFile(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	cfg, err := loadConfig([]string{dir})
	if err != nil {
		t.Fatalf("LoadConfig без файла: %v", err)
	}

	if cfg.Server.Port != 2121 {
		t.Errorf("Server.Port = %d, want 2121 (дефолт)", cfg.Server.Port)
	}
	if cfg.Server.Address != "127.0.0.1" {
		t.Errorf("Server.Address = %q, want 127.0.0.1", cfg.Server.Address)
	}
	if cfg.Server.Transport != TransportStd {
		t.Errorf("Server.Transport = %q, want %q", cfg.Server.Transport, TransportStd)
	}
	if cfg.Logger.Level != "info" || cfg.Logger.ConsoleLevel != "debug" {
		t.Errorf("Logger = %+v, want level=info console_level=debug", cfg.Logger)
	}
	if cfg.Database.Uri != "data.db" {
		t.Errorf("Database.Uri = %q, want data.db", cfg.Database.Uri)
	}
	wantRoot, err := filepath.Abs(filepath.Join(".", "files"))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Clean(cfg.Filesystem.Root) != filepath.Clean(wantRoot) {
		t.Errorf("Filesystem.Root = %q, want %q", cfg.Filesystem.Root, wantRoot)
	}
}

// TestLoadConfigFileKeys держит соответствие ключей файла полям структуры:
// viper читает mapstructure, а не json-теги, и многословные ключи без тега
// теряются молча — «console_level» уезжает в несуществующее поле.
func TestLoadConfigFileKeys(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, `{
	  "server": {"transport": "gnet", "public_ip": "203.0.113.7", "idle_timeout": 30, "max_sessions": 4,
	            "passive_from": 50000, "passive_to": 50100, "data_io_timeout": 90},
	  "logger": {"level": "debug", "console_level": "warn", "file": "log/out.log",
	            "file_level": "error", "max_size_mb": 25, "max_backups": 5,
	            "add_source": true, "color": "never"},
	  "database": {"uri": "var/db.sqlite"},
	  "filesystem": {"root": "`+filepathToJSON(filepath.Join(dir, "pub"))+`"},
	  "accounts": {"users": [{"username": "u1", "password": "p1", "home": "u1"}]}
	}`)
	cfg, err := loadConfig([]string{dir})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	checks := []struct {
		name string
		got  any
		want any
	}{
		{"server.public_ip", cfg.Server.PublicIp, "203.0.113.7"},
		{"server.transport", cfg.Server.Transport, "gnet"},
		{"server.idle_timeout", cfg.Server.IdleTimeout, 30},
		{"server.max_sessions", cfg.Server.MaxSessions, 4},
		{"server.passive_from", cfg.Server.PassiveFrom, 50000},
		{"server.passive_to", cfg.Server.PassiveTo, 50100},
		{"server.data_io_timeout", cfg.Server.DataIoTimeout, 90},
		{"logger.level", cfg.Logger.Level, "debug"},
		{"logger.console_level", cfg.Logger.ConsoleLevel, "warn"},
		{"logger.file", cfg.Logger.File, "log/out.log"},
		{"logger.file_level", cfg.Logger.FileLevel, "error"},
		{"logger.max_size_mb", cfg.Logger.MaxSizeMB, 25},
		{"logger.max_backups", cfg.Logger.MaxBackups, 5},
		{"logger.add_source", cfg.Logger.AddSource, true},
		{"logger.color", cfg.Logger.Color, "never"},
		{"database.uri", cfg.Database.Uri, "var/db.sqlite"},
		{"filesystem.root", filepath.Clean(cfg.Filesystem.Root), filepath.Clean(filepath.Join(dir, "pub"))},
		{"accounts.users[0].home", cfg.Accounts.Users[0].Home, "u1"},
	}

	for _, c := range checks {
		if got := c.got; got != c.want {
			t.Errorf("%s = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestLoadConfigEnvOverrides: переменные окружения перекрывают файл — то, что
// обещает корневой AGENTS.md («порт и корень задаются окружением»).
func TestLoadConfigEnvOverrides(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, `{"server": {"port": 2121}, "filesystem": {"root": "from-file"}}`)
	t.Setenv("FTP_PORT", "21210")
	t.Setenv("FTP_ROOT", filepath.Join(dir, "from-env"))
	t.Setenv("FTP_LOG_LEVEL", "trace")
	t.Setenv("FTP_ADDRESS", "0.0.0.0")
	t.Setenv("FTP_TRANSPORT", "gnet")

	cfg, err := loadConfig([]string{dir})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	if cfg.Server.Port != 21210 {
		t.Errorf("Server.Port = %d, want 21210 из FTP_PORT", cfg.Server.Port)
	}
	if cfg.Filesystem.Root != filepath.Join(dir, "from-env") {
		t.Errorf("Filesystem.Root = %q, want из FTP_ROOT", cfg.Filesystem.Root)
	}
	if cfg.Logger.Level != "trace" {
		t.Errorf("Logger.Level = %q, want trace", cfg.Logger.Level)
	}
	if cfg.Server.Address != "0.0.0.0" {
		t.Errorf("Server.Address = %q, want 0.0.0.0", cfg.Server.Address)
	}
	if cfg.Server.Transport != "gnet" {
		t.Errorf("Server.Transport = %q, want gnet из FTP_TRANSPORT", cfg.Server.Transport)
	}
}

// TestLoadConfigBrokenFile: битый JSON — ошибка с контекстом, а не тихий откат
// к дефолтам.
func TestLoadConfigBrokenFile(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, `{"server": {"port": `)

	if _, err := loadConfig([]string{dir}); err == nil {
		t.Fatal("битый config.json принят без ошибки")
	}
}

// TestLoadConfigFindsLocalFile проверяет боевую сборку путей: LoadConfig обязан
// включать «.», иначе запуск из папки проекта читает дефолты вместо конфига.
func TestLoadConfigFindsLocalFile(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, `{"server": {"port": 2199}}`)
	t.Chdir(dir)

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Server.Port != 2199 {
		t.Errorf("Server.Port = %d, want 2199 из ./config.json", cfg.Server.Port)
	}
}

func writeConfig(t *testing.T, dir, body string) {
	t.Helper()

	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// filepathToJSON превращает путь в строку, безопасную для вставки в JSON:
// обратные слеши Windows иначе читаются как экранирование.
func filepathToJSON(p string) string {
	return filepath.ToSlash(p)
}
