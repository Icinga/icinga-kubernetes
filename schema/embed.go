package schema

import "embed"

// MySQLSchemaDir contains the initial MySQL schema and its SQL upgrades.
//
//go:embed mysql
var MySQLSchemaDir embed.FS

// PgsqlSchemaDir contains the initial PostgreSQL schema.
//
//go:embed pgsql
var PgsqlSchemaDir embed.FS
