package schema

import "embed"

// MySQLSchemaDir and PgsqlSchemaDir are the embedded directories containing
// the MySQL and PostgreSQL schema and upgrade files. It is used by ApplySchema()
// to populate an empty database with the initial schema or apply any pending
// upgrades.
//
//go:embed mysql
var MySQLSchemaDir embed.FS

//go:embed pgsql
var PgsqlSchemaDir embed.FS
