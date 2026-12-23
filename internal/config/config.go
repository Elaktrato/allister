// Package config loads runtime configuration from the environment.
package config

import "os"

type Config struct {
	Port             string
	DataDir          string
	BackupDir        string // the automatic backups' folder, its own mount
	GoogleBooksKey   string
	TMDBKey          string
	IGDBClientID     string
	IGDBClientSecret string
	SteamAPIKey      string
	MALClientID      string
	// TrustedProxies is TRUSTED_PROXIES: the proxies (IPs or CIDRs, comma
	// separated) whose forwarded client address and scheme are believed.
	TrustedProxies string
	// ResetAccess is ALLISTER_RESET_ACCESS: when set, every start switches
	// the password lock off.
	ResetAccess string
	// PrivateTargets is ALLISTER_PRIVATE_TARGETS: who may send
	// notifications and backup uploads to private addresses ("admin", the
	// default, or "all").
	PrivateTargets string
}

func Load() Config {
	return Config{
		Port:             env("PORT", "8080"),
		DataDir:          env("DATA_DIR", "/data"),
		BackupDir:        env("BACKUP_DIR", "/backups"),
		GoogleBooksKey:   env("GOOGLE_BOOKS_API_KEY", ""),
		TMDBKey:          env("TMDB_API_KEY", ""),
		IGDBClientID:     env("IGDB_CLIENT_ID", ""),
		IGDBClientSecret: env("IGDB_CLIENT_SECRET", ""),
		SteamAPIKey:      env("STEAM_API_KEY", ""),
		MALClientID:      env("MAL_CLIENT_ID", ""),
		TrustedProxies:   env("TRUSTED_PROXIES", ""),
		ResetAccess:      env("ALLISTER_RESET_ACCESS", ""),
		PrivateTargets:   env("ALLISTER_PRIVATE_TARGETS", ""),
	}
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
