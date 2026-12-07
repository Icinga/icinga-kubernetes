package daemon

import (
	"context"
	"encoding/pem"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/metrics"
	"github.com/icinga/icinga-kubernetes/internal/schema"
	"github.com/jmoiron/sqlx"
	"github.com/pkg/errors"
	v1 "k8s.io/api/core/v1"
	kmetav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func SyncPrometheusConfig(ctx context.Context, db *database.DB, config *metrics.PrometheusConfig, clusterUuid types.UUID) error {
	if config.Url != "" {
		toDb := []schema.Config{
			{ClusterUuid: clusterUuid, Key: schema.ConfigKeyPrometheusUrl, Value: config.Url, Locked: types.MakeBool(true)},
		}

		if config.TlsOptions.Insecure != nil {
			toDb = append(
				toDb,
				schema.Config{ClusterUuid: clusterUuid, Key: schema.ConfigKeyPrometheusInsecure, Value: strconv.FormatBool(*config.TlsOptions.Insecure), Locked: types.MakeBool(true)},
			)
		}

		if config.TlsOptions.Enable != nil {
			toDb = append(
				toDb,
				schema.Config{ClusterUuid: clusterUuid, Key: schema.ConfigKeyPrometheusTls, Value: strconv.FormatBool(*config.TlsOptions.Enable), Locked: types.MakeBool(true)},
			)

			if *config.TlsOptions.Enable {
				if config.TlsOptions.Ca != "" {
					toDb = append(
						toDb,
						schema.Config{ClusterUuid: clusterUuid, Key: schema.ConfigKeyPrometheusCa, Value: config.TlsOptions.Ca, Locked: types.MakeBool(true)},
					)
				}
				if config.TlsOptions.Cert != "" {
					toDb = append(
						toDb,
						schema.Config{ClusterUuid: clusterUuid, Key: schema.ConfigKeyPrometheusCert, Value: config.TlsOptions.Cert, Locked: types.MakeBool(true)},
					)
				}
				if config.TlsOptions.Key != "" {
					toDb = append(
						toDb,
						schema.Config{ClusterUuid: clusterUuid, Key: schema.ConfigKeyPrometheusKey, Value: config.TlsOptions.Key, Locked: types.MakeBool(true)},
					)
				}
			}
		}

		if config.Username != "" {
			toDb = append(
				toDb,
				schema.Config{ClusterUuid: clusterUuid, Key: schema.ConfigKeyPrometheusUsername, Value: config.Username, Locked: types.MakeBool(true)},
				schema.Config{ClusterUuid: clusterUuid, Key: schema.ConfigKeyPrometheusPassword, Value: config.Password, Locked: types.MakeBool(true)},
			)
		}

		if config.Token != "" {
			toDb = append(
				toDb,
				schema.Config{ClusterUuid: clusterUuid, Key: schema.ConfigKeyPrometheusToken, Value: config.Token, Locked: types.MakeBool(true)},
			)
		}

		if config.TokenFile != "" {
			toDb = append(
				toDb,
				schema.Config{ClusterUuid: clusterUuid, Key: schema.ConfigKeyPrometheusTokenFile, Value: config.TokenFile, Locked: types.MakeBool(true)},
			)
		}

		if err := db.ExecTx(ctx, nil, func(ctx context.Context, tx *sqlx.Tx) error {
			if _, err := tx.ExecContext(
				ctx,
				fmt.Sprintf(
					`DELETE FROM %q WHERE "cluster_uuid" = ? AND "key" LIKE ? AND "locked" = ?`,
					database.TableName(&schema.Config{}),
				),
				clusterUuid,
				`prometheus.%`,
				types.MakeBool(true),
			); err != nil {
				return errors.Wrap(err, "cannot delete Prometheus config")
			}

			stmt, _ := db.BuildUpsertStmt(schema.Config{})
			if _, err := tx.NamedExecContext(ctx, stmt, toDb); err != nil {
				return errors.Wrap(err, "cannot upsert Prometheus config")
			}

			return nil
		}); err != nil {
			return errors.Wrap(err, "transaction failed")
		}
	} else {
		tmpConfig := *config
		if err := db.ExecTx(ctx, nil, func(ctx context.Context, tx *sqlx.Tx) error {
			if _, err := tx.ExecContext(
				ctx,
				fmt.Sprintf(
					`DELETE FROM %q WHERE "cluster_uuid" = ? AND "key" LIKE ? AND "locked" = ?`,
					database.TableName(&schema.Config{}),
				),
				clusterUuid,
				`prometheus.%`,
				types.MakeBool(true),
			); err != nil {
				return errors.Wrap(err, "cannot delete Prometheus config")
			}

			query := db.BuildSelectStmt(&schema.Config{}, &schema.Config{}) + ` WHERE "cluster_uuid" = ? AND "key" LIKE ?`
			//nolint:sqlclosecheck // False positive, does not detect deferred close: https://github.com/ryanrolds/sqlclosecheck/issues/43
			rows, err := tx.QueryxContext(ctx, db.Rebind(query), clusterUuid, `prometheus.%`)
			if err != nil {
				return errors.Wrap(err, "cannot fetch Prometheus config from DB")
			}
			defer func() { _ = rows.Close() }()

			for rows.Next() {
				var r schema.Config
				if err := rows.StructScan(&r); err != nil {
					return errors.Wrap(err, "cannot fetch Prometheus config from DB")
				}

				switch r.Key {
				case schema.ConfigKeyPrometheusUrl:
					if tmpConfig.Url == "" {
						tmpConfig.Url = r.Value
					}
				case schema.ConfigKeyPrometheusInsecure:
					if tmpConfig.TlsOptions.Insecure == nil {
						b, err := strconv.ParseBool(r.Value)
						if err != nil {
							return errors.Wrapf(err, "cannot parse Prometheus config %q from DB", r.Key)
						}
						tmpConfig.TlsOptions.Insecure = &b
					}
				case schema.ConfigKeyPrometheusTls:
					if tmpConfig.TlsOptions.Enable == nil {
						b, err := strconv.ParseBool(r.Value)
						if err != nil {
							return errors.Wrapf(err, "cannot parse Prometheus config %q from DB", r.Key)
						}
						tmpConfig.TlsOptions.Enable = &b
					}
				case schema.ConfigKeyPrometheusCa:
					if tmpConfig.TlsOptions.Ca == "" {
						tmpConfig.TlsOptions.Ca, err = pemFromDb(r.Key, r.Value)
						if err != nil {
							return err
						}
					}
				case schema.ConfigKeyPrometheusCert:
					if tmpConfig.TlsOptions.Cert == "" {
						tmpConfig.TlsOptions.Cert, err = pemFromDb(r.Key, r.Value)
						if err != nil {
							return err
						}
					}
				case schema.ConfigKeyPrometheusKey:
					if tmpConfig.TlsOptions.Key == "" {
						tmpConfig.TlsOptions.Key, err = pemFromDb(r.Key, r.Value)
						if err != nil {
							return err
						}
					}
				case schema.ConfigKeyPrometheusUsername:
					if tmpConfig.Username == "" {
						tmpConfig.Username = r.Value
					}
				case schema.ConfigKeyPrometheusPassword:
					if tmpConfig.Password == "" {
						tmpConfig.Password = r.Value
					}
				case schema.ConfigKeyPrometheusToken:
					if tmpConfig.Token == "" {
						tmpConfig.Token = r.Value
					}
				case schema.ConfigKeyPrometheusTokenFile:
					// The token file is only honored from the local configuration. Taken from
					// the database, it would let Icinga Web send any file the daemon can read,
					// such as its service account token, to a Prometheus URL of its choice.
				}
			}

			return rows.Err()
		}); err != nil {
			return errors.Wrap(err, "cannot retrieve Prometheus config")
		}

		if err := tmpConfig.Validate(); err != nil {
			return errors.Wrap(err, "Prometheus config is invalid")
		}

		if _, err := tmpConfig.TlsOptions.MakeConfig(""); err != nil {
			return errors.Wrap(err, "Prometheus TLS config is invalid")
		}

		*config = tmpConfig
	}

	return nil
}

// AutoDetectPrometheus tries to auto-detect the Prometheus service in the
// monitoring namespace and if found sets the URL in the supplied Prometheus
// configuration. The first service with the label "app.kubernetes.io/name=prometheus"
// is used. Currently, only the ServiceTypes ClusterIP and NodePort are supported.
func AutoDetectPrometheus(ctx context.Context, clientset *kubernetes.Clientset, config *metrics.PrometheusConfig) error {
	services, err := clientset.CoreV1().Services("monitoring").List(ctx, kmetav1.ListOptions{
		LabelSelector: "app.kubernetes.io/name=prometheus",
	})
	if err != nil {
		return errors.Wrap(err, "cannot list Prometheus services")
	}

	if len(services.Items) == 0 {
		return errors.New("no Prometheus service found")
	}

	var ip string
	var port int32

	// Check if we are running in a Kubernetes cluster. If so, use the service's
	// ClusterIP. Otherwise, use the API Server's IP and NodePort.
	if _, err := rest.InClusterConfig(); err == nil {
		for _, service := range services.Items {
			if service.Spec.Type == v1.ServiceTypeClusterIP {
				ip = service.Spec.ClusterIP
				port = service.Spec.Ports[0].Port

				break
			}
		}
	} else if errors.Is(err, rest.ErrNotInCluster) {
		for _, service := range services.Items {
			if service.Spec.Type == v1.ServiceTypeNodePort {
				ip = strings.Split(clientset.RESTClient().Get().URL().Host, ":")[0]
				port = service.Spec.Ports[0].NodePort

				break
			}
		}
	}

	if ip == "" {
		return errors.New("no Prometheus found")
	}

	config.Url = "http://" + net.JoinHostPort(ip, strconv.FormatInt(int64(port), 10))

	return nil
}

// pemFromDb returns value if it is PEM content. Paths are only honored from
// the local configuration. Taken from the database, a path would let Icinga
// Web make the daemon read any file it can access.
func pemFromDb(key schema.ConfigKey, value string) (string, error) {
	if block, _ := pem.Decode([]byte(value)); block == nil {
		return "", errors.Errorf("Prometheus config %q from DB must be PEM-encoded", key)
	}

	return value, nil
}
