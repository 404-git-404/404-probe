package ha

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
)

func verifyReplica(ctx context.Context, database string, schema int) error {
	dsn := url.URL{Scheme: "file", Path: database, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return err
	}
	defer db.Close()
	var check string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&check); err != nil || check != "ok" {
		return errors.New("副本 quick_check 失败")
	}
	var current int
	if err := db.QueryRowContext(ctx, "SELECT MAX(version) FROM schema_migrations").Scan(&current); err != nil || current != schema {
		return errors.New("副本 schema 与 head 不一致")
	}
	return nil
}

func ReadReplicaConfig(path string) (map[string][]byte, error) {
	data, err := readLimitedFile(path, configLimit)
	if err != nil {
		return nil, err
	}
	if err := validateConfigPackage(data); err != nil {
		return nil, err
	}
	var bundle configPackage
	if err := json.Unmarshal(data, &bundle); err != nil {
		return nil, err
	}
	return bundle.Files, nil
}
