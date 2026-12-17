package config

import "time"

var Defaults = Config{
	port:        "8080",
	environment: "development",
	logLevel:    "info",
	logFormat:   "text",

	accessTokenTimeout:  time.Hour * 3,      // 3h
	refreshTokenTimeout: time.Hour * 24 * 7, // 7d

	eventRetentionCount: 10_000,
	eventRetentionAge:   30 * 24 * time.Hour,
	eventPruneInterval:  time.Hour,

	storageBackend: "local",
	storageDir:     "./data/blobs",
	s3Region:       "us-east-1",

	maxFileSize:    10 << 30, // 10 GiB
	libraryQuota:   0,        // unlimited
	userQuota:      0,        // unlimited
	blobGCGrace:    24 * time.Hour,
	blobGCInterval: time.Hour,

	openRegistration: false, // accounts come from admins (PROTOCOL.md §18.4)
	invitationTTL:    7 * 24 * time.Hour,

	smtpPort: 587,
	smtpTLS:  "starttls",

	minVersionInterval:    2 * time.Second,
	maxSquashWindow:       24 * time.Hour,
	contentVerifyInterval: time.Minute,
	contentVerifyRate:     64 << 20, // 64 MiB/s

	cookieSecure:    true,
	downloadLinkTTL: 10 * time.Minute,

	pushInterval:     5 * time.Second,
	pushPollInterval: time.Second,

	indexWorkers:       2,
	indexPollInterval:  2 * time.Second,
	indexSweepInterval: time.Hour,
	indexMaxFileSize:   100 << 20, // 100 MiB
	indexMaxText:       1 << 20,   // 1 MiB
	indexTimeout:       2 * time.Minute,
	indexPDFToText:     "pdftotext",

	postgresHost:    "localhost",
	postgresPort:    "5432",
	postgresUser:    "postgres",
	postgresDb:      "app",
	postgresSslmode: "disable",
}
