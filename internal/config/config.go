package config

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	HTTPAddr        string
	TCPAddr         string
	UDPAddr         string
	GRPCAddr        string
	CatalogGRPCTarget string

	BackendHTTPURL string
	BackendTCPAddr string
	BackendUDPAddr string

	BackendDBPath string
	CatalogDBPath string
	SeedFilePath  string

	JWTSecret   string
	AdminSecret string
	GRPCTimeout time.Duration

	RedisAddr       string
	RedisPassword   string
	RedisTTLSeconds int
	RedisEnabled    bool
}

// LoadDotEnv loads key=value pairs from a .env file if present without overriding existing env vars.
func LoadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		k := strings.TrimSpace(parts[0])
		v := strings.TrimSpace(parts[1])
		v = strings.Trim(v, `"'`)
		if os.Getenv(k) == "" {
			_ = os.Setenv(k, v)
		}
	}
}

func Load() Config {
	LoadDotEnv(".env")

	return Config{
		HTTPAddr:          getEnv("HTTP_ADDR", ":8080"),
		TCPAddr:           getEnv("TCP_ADDR", ":9090"),
		UDPAddr:           getEnv("UDP_ADDR", ":9091"),
		GRPCAddr:          getEnv("GRPC_ADDR", ":9092"),
		CatalogGRPCTarget: getEnv("CATALOG_GRPC_TARGET", "localhost:9092"),

		BackendHTTPURL: getEnv("BACKEND_HTTP_URL", "http://localhost:8080"),
		BackendTCPAddr: getEnv("BACKEND_TCP_ADDR", "localhost:9090"),
		BackendUDPAddr: getEnv("BACKEND_UDP_ADDR", "localhost:9091"),

		BackendDBPath: getEnv("BACKEND_DB_PATH", "data/backend.db"),
		CatalogDBPath: getEnv("CATALOG_DB_PATH", "data/catalog.db"),
		SeedFilePath:  getEnv("SEED_FILE_PATH", "seed/manga.json"),

		JWTSecret:   getEnv("JWT_SECRET", "dev-only-change-in-production"),
		AdminSecret: getEnv("ADMIN_SECRET", "mangahub-admin-demo"),
		GRPCTimeout: time.Duration(getEnvInt("GRPC_TIMEOUT_MS", 2000)) * time.Millisecond,

		RedisAddr:       getEnv("REDIS_ADDR", "localhost:6379"),
		RedisPassword:   getEnv("REDIS_PASSWORD", ""),
		RedisTTLSeconds: getEnvInt("REDIS_TTL_SECONDS", 30),
		RedisEnabled:    getEnvBool("REDIS_ENABLED", true),
	}
}

func getEnv(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}

func getEnvBool(key string, fallback bool) bool {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		b, err := strconv.ParseBool(v)
		if err == nil {
			return b
		}
	}
	return fallback
}
