package config

import "time"

var Defaults = Config{
	port:        "8080",
	environment: "development",
	logLevel:    "info",
	logFormat:   "text",

	accessTokenTimeout:  time.Minute * 15,    // 15m
	refreshTokenTimeout: time.Hour * 24 * 14, // 14d

	eventRetentionCount: 10_000,
	eventRetentionAge:   30 * 24 * time.Hour,
	eventPruneInterval:  time.Hour,

	postgresHost:    "localhost",
	postgresPort:    "5432",
	postgresUser:    "postgres",
	postgresDb:      "app",
	postgresSslmode: "disable",
}
