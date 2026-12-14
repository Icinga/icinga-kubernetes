# Configuration via YAML File

The configuration is stored in `/etc/icinga-kubernetes/config.yml`.
See [config.example.yml](../config.example.yml) for an example configuration.

## Database Configuration

Connection configuration for the database to which Icinga for Kubernetes
synchronizes monitoring data. This is also the database used in
[Icinga for Kubernetes Web](https://icinga.com/docs/icinga-kubernetes-web)
to view and work with the data.

| Option        | Description                                                                                        |
|---------------|----------------------------------------------------------------------------------------------------|
| type          | **Optional.** `mysql` (default) for MySQL or MariaDB, or `pgsql` for PostgreSQL.                   |
| host          | **Required.** Database host or Unix socket location.                                               |
| port          | **Optional.** Defaults to `3306` for `mysql` and `5432` for `pgsql`.                               |
| database      | **Required.** Database name.                                                                       |
| user          | **Required.** Database username.                                                                   |
| password      | **Optional.** Database password. Mutually exclusive with `password_file`.                          |
| password_file | **Optional.** Path to a file containing the database password. Mutually exclusive with `password`. |
| tls           | **Optional.** Whether to use TLS.                                                                  |
| cert          | **Optional.** Path to TLS client certificate.                                                      |
| key           | **Optional.** Path to TLS private key.                                                             |
| ca            | **Optional.** Path to TLS CA certificate.                                                          |
| insecure      | **Optional.** Skip verification of the database server.                                            |

For a Unix socket connection, set `host` to the absolute path to the socket
file for MySQL or MariaDB, or the absolute path to the socket directory for
PostgreSQL.

## Logging Configuration

| Option     | Description                                                                                                                                                              |
|------------|--------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| level      | **Optional.** Default logging level. Can be set to `fatal`, `error`, `warn`, `info` or `debug`. If not set, defaults to `info`.                                          |
| output     | **Optional.** Logging output. Can be set to `console` (stderr) or `systemd-journald`. If not set, logs to systemd-journald when running under systemd, otherwise stderr. |
| interval   | **Optional.** Interval for periodic logging defined as duration string. Valid units are `ms`, `s`, `m`, `h`. Defaults to `20s`.                                          |
| options    | **Optional.** Map of component names to log levels, overriding `level` for those components. See [Logging Components](#logging-components).                              |
| kubernetes | **Optional.** Verbosity of the Kubernetes client libraries, from `0` to `9`. If not set, defaults to `0`. See [Kubernetes Client Logging](#kubernetes-client-logging).   |

## Namespaces Configuration

Namespaces whose resources Icinga for Kubernetes synchronizes.
At most one of `include` and `exclude` may be set. If neither is set, all namespaces are synchronized.
Defined in the `namespaces` section of the configuration file.
See [Namespace Filtering](#namespace-filtering).

| Option  | Description                                                    |
|---------|----------------------------------------------------------------|
| include | **Optional.** List of namespaces to synchronize exclusively.   |
| exclude | **Optional.** List of namespaces not to synchronize.           |

## Rate Limit Configuration

Client-side rate limit of the requests to the Kubernetes API, shared by all of them.
Defined in the `rate_limit` section of the configuration file.

| Option | Description                                                                                                                                                    |
|--------|----------------------------------------------------------------------------------------------------------------------------------------------------------------|
| qps    | **Optional.** Sustained number of requests per second. Must not be `0`. A negative value disables the rate limit. Defaults to `5`.                             |
| burst  | **Optional.** How many requests may be sent at once before being throttled to `qps`. Must be greater than `0`. Ignored if `qps` is negative. Defaults to `10`. |

## Container Logs Configuration

Synchronization of the logs of all started containers, which are shown in
[Icinga for Kubernetes Web](https://icinga.com/docs/icinga-kubernetes-web).
Defined in the `container_logs` section of the configuration file.

Container logs are kept for one hour only: logs are stored in chunks of up to
one minute, and each chunk is deleted one hour after its last line. The
retention is not configurable and also applies if synchronization is disabled.

| Option | Description                                                                                               |
|--------|-----------------------------------------------------------------------------------------------------------|
| enable | **Optional.** Whether to synchronize container logs. Can be set to `true` or `false`. Defaults to `true`. |

## Icinga Notifications Configuration

Connection configuration for the [Icinga Notifications API](https://icinga.com/docs/icinga-notifications/latest/doc/20-HTTP-API/#http-api).
Defined in the `notifications` section of the configuration file. If `url` is
not set, the configuration stored in the database (e.g. set via Icinga for Kubernetes Web)
is used, if any.

Which authentication options are required depends on the scheme of `url`:

* `http`: Unencrypted HTTP connection. `username` and `password` or
  `password_file` are required.
* `https`: HTTPS connection. Either `username` and `password` or `password_file`,
  or `cert` and `key` are required.
* `unix`: HTTP connection over a Unix domain socket. Authentication is based on
  the operating system user, so `username`, `password` and `password_file` must
  not be set.

| Option         | Description                                                                                                                                                                                                                                                  |
|----------------|--------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| url            | **Optional.** Icinga Notifications API URL, e.g. `http://localhost:5680` or `unix:///path/to/socket`. If not set, it is taken from the database. If it is not set there either, notifications are disabled.                                                  |
| icingaweb2_url | **Optional.** Absolute base URL of Icinga Web 2, e.g. `https://example.com/icingaweb2`. Used to build the object URLs sent with each event. If not set, it is taken from the database. If it is not set there either, events are sent without an object URL. |
| username       | **Optional.** Username for authenticating the Icinga for Kubernetes source in Icinga Notifications.                                                                                                                                                          |
| password       | **Optional.** Password for authenticating the Icinga for Kubernetes source in Icinga Notifications. Mutually exclusive with `password_file`.                                                                                                                 |
| password_file  | **Optional.** Path to a file containing the password. Mutually exclusive with `password`.                                                                                                                                                                    |
| ca             | **Optional.** Path to a CA certificate used to verify the Icinga Notifications API server certificate.                                                                                                                                                       |
| cert           | **Optional.** Path to a TLS client certificate for `https`. Requires `key`.                                                                                                                                                                                  |
| key            | **Optional.** Path to the TLS client private key for `https`. Requires `cert`.                                                                                                                                                                               |
| insecure       | **Optional.** Skip verification of the server certificate. Can be set to `true` or `false`. Defaults to `false`.                                                                                                                                             |

## Prometheus Configuration

Connection configuration for a Prometheus instance that collects metrics from
your Kubernetes cluster, from which Icinga for Kubernetes
[synchronizes predefined metrics](01-About.md#metric-sync) to display charts in
the UI. Defined in the `prometheus` section of the configuration file. If one of
username or password is set, both must be set. Basic authentication and token
authentication are mutually exclusive. If token authentication is used, only one
of `token` or `token_file` may be set.

If `url` is not set, the configuration stored in the database (e.g. set via
Icinga for Kubernetes Web) is used, if any. Without a URL there either,
Icinga for Kubernetes looks for a service labeled
`app.kubernetes.io/name=prometheus` in the `monitoring` namespace. Running
inside the cluster, it uses the first such service of type `ClusterIP`.
Otherwise, it uses the first one of type `NodePort` on the host of the
Kubernetes API server.

| Option     | Description                                                                                                                                                                                                                                                                                             |
|------------|---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| url        | **Optional.** Prometheus server URL. If not set, it is taken from the database or auto-detected. If neither yields one, metric synchronization is disabled.                                                                                                                                             |
| insecure   | **Optional.** Skip the TLS/SSL certificate verification. Can be set to 'true' or 'false'. If not set, defaults to 'false'.                                                                                                                                                                              |
| username   | **Optional.** Prometheus username.                                                                                                                                                                                                                                                                      |
| password   | **Optional.** Prometheus password.                                                                                                                                                                                                                                                                      |
| token      | **Optional.** Bearer token for authenticating with Prometheus.                                                                                                                                                                                                                                          |
| token_file | **Optional.** Path to a file containing the bearer token for authenticating with Prometheus. The file must exist and not be empty when the daemon starts, and is re-read at most once a minute to pick up rotated tokens. Only taken from the configuration file or environment, never from Icinga Web. |

# Configuration via Environment Variables

**All** environment variables are prefixed with `ICINGA_FOR_KUBERNETES_`.
The database type would therefore be `ICINGA_FOR_KUBERNETES_DATABASE_TYPE`.
The configurations set by environment variables override the ones set by YAML.

## Database Configuration

| Env                    | Description                                                                                                 |
|------------------------|-------------------------------------------------------------------------------------------------------------|
| DATABASE_TYPE          | **Optional.** `mysql` (default) for MySQL or MariaDB, or `pgsql` for PostgreSQL.                            |
| DATABASE_HOST          | **Required.** Database host or Unix socket location.                                                        |
| DATABASE_PORT          | **Optional.** Defaults to `3306` for `mysql` and `5432` for `pgsql`.                                        |
| DATABASE_DATABASE      | **Required.** Database name.                                                                                |
| DATABASE_USER          | **Required.** Database username.                                                                            |
| DATABASE_PASSWORD      | **Optional.** Database password. Mutually exclusive with `DATABASE_PASSWORD_FILE`.                          |
| DATABASE_PASSWORD_FILE | **Optional.** Path to a file containing the database password. Mutually exclusive with `DATABASE_PASSWORD`. |

See the [database settings](#database-configuration) for Unix socket paths.

## Logging Configuration

| Env                | Description                                                                                                                                                              |
|--------------------|--------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| LOGGING_LEVEL      | **Optional.** Default logging level. Can be set to `fatal`, `error`, `warn`, `info` or `debug`. If not set, defaults to `info`.                                          |
| LOGGING_OUTPUT     | **Optional.** Logging output. Can be set to `console` (stderr) or `systemd-journald`. If not set, logs to systemd-journald when running under systemd, otherwise stderr. |
| LOGGING_INTERVAL   | **Optional.** Interval for periodic logging defined as duration string. Valid units are `ms`, `s`, `m`, `h`. Defaults to `20s`.                                          |
| LOGGING_OPTIONS    | **Optional.** Comma-separated list of `component:level` pairs, overriding `LOGGING_LEVEL` for those components. See [Logging Components](#logging-components).           |
| LOGGING_KUBERNETES | **Optional.** Verbosity of the Kubernetes client libraries, from `0` to `9`. If not set, defaults to `0`. See [Kubernetes Client Logging](#kubernetes-client-logging).   |

## Namespaces Configuration

| Env                | Description                                                                  |
|--------------------|------------------------------------------------------------------------------|
| NAMESPACES_INCLUDE | **Optional.** Comma-separated list of namespaces to synchronize exclusively. |
| NAMESPACES_EXCLUDE | **Optional.** Comma-separated list of namespaces not to synchronize.         |

## Rate Limit Configuration

| Env              | Description                                                                                                                                                    |
|------------------|----------------------------------------------------------------------------------------------------------------------------------------------------------------|
| RATE_LIMIT_QPS   | **Optional.** Sustained number of requests per second. Must not be `0`. A negative value disables the rate limit. Defaults to `5`.                             |
| RATE_LIMIT_BURST | **Optional.** How many requests may be sent at once before being throttled to `qps`. Must be greater than `0`. Ignored if `qps` is negative. Defaults to `10`. |

## Container Logs Configuration

| Env                   | Description                                                                                                                                                                  |
|-----------------------|------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| CONTAINER_LOGS_ENABLE | **Optional.** Whether to synchronize container logs. Can be set to `true` or `false`. Defaults to `true`. See [Container Logs Configuration](#container-logs-configuration). |

## Icinga Notifications Configuration <a id="icinga-notifications-env-vars"></a>

| Env                          | Description                                                                                                                                                                                                               |
|------------------------------|---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| NOTIFICATIONS_URL            | **Optional.** Icinga Notifications API URL. If not set, it is taken from the database. If it is not set there either, notifications are disabled. See [Notifications Configuration](#icinga-notifications-configuration). |
| NOTIFICATIONS_ICINGAWEB2_URL | **Optional.** Absolute base URL of Icinga Web 2. If not set, it is taken from the database. If it is not set there either, events are sent without an object URL.                                                         |
| NOTIFICATIONS_USERNAME       | **Optional.** Username for authenticating the Icinga for Kubernetes source in Icinga Notifications.                                                                                                                       |
| NOTIFICATIONS_PASSWORD       | **Optional.** Password for authenticating the Icinga for Kubernetes source in Icinga Notifications. Mutually exclusive with `NOTIFICATIONS_PASSWORD_FILE`.                                                                |
| NOTIFICATIONS_PASSWORD_FILE  | **Optional.** Path to a file containing the password. Mutually exclusive with `NOTIFICATIONS_PASSWORD`.                                                                                                                   |
| NOTIFICATIONS_CA             | **Optional.** Path to a CA certificate used to verify the Icinga Notifications API server certificate.                                                                                                                    |
| NOTIFICATIONS_CERT           | **Optional.** Path to a TLS client certificate for `https`. Requires `NOTIFICATIONS_KEY`.                                                                                                                                 |
| NOTIFICATIONS_KEY            | **Optional.** Path to the TLS client private key for `https`. Requires `NOTIFICATIONS_CERT`.                                                                                                                              |
| NOTIFICATIONS_INSECURE       | **Optional.** Skip verification of the server certificate. Can be set to `true` or `false`. Defaults to `false`.                                                                                                          |

## Prometheus Configuration

| Env                   | Description                                                                                                                                                                                                                                                                                             |
|-----------------------|---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| PROMETHEUS_URL        | **Optional.** Prometheus server URL. If not set, it is taken from the database or auto-detected. If neither yields one, metric synchronization is disabled.                                                                                                                                             |
| PROMETHEUS_INSECURE   | **Optional.** Skip the TLS/SSL certificate verification. Can be set to 'true' or 'false'. If not set, defaults to 'false'.                                                                                                                                                                              |
| PROMETHEUS_USERNAME   | **Optional.** Prometheus username.                                                                                                                                                                                                                                                                      |
| PROMETHEUS_PASSWORD   | **Optional.** Prometheus password.                                                                                                                                                                                                                                                                      |
| PROMETHEUS_TOKEN      | **Optional.** Bearer token for authenticating with Prometheus.                                                                                                                                                                                                                                          |
| PROMETHEUS_TOKEN_FILE | **Optional.** Path to a file containing the bearer token for authenticating with Prometheus. The file must exist and not be empty when the daemon starts, and is re-read at most once a minute to pick up rotated tokens. Only taken from the configuration file or environment, never from Icinga Web. |

## Logging Components

Icinga for Kubernetes logs through a named component logger for each
synchronized resource and for each subsystem. Give a single component its own
level with the `options` map, or with `LOGGING_OPTIONS` as a comma-separated
list of `component:level` pairs. Components without their own level use `level`.

```yaml
logging:
  level: info
  options:
    database: debug
    prometheus: error
```

The same setting as an environment variable:

```bash
ICINGA_FOR_KUBERNETES_LOGGING_OPTIONS="database:debug,prometheus:error"
```

The component names are `cluster-removal`, `config-maps`, `container-logs`,
`cron-jobs`, `daemon-sets`, `database`, `deployments`, `endpoints`, `events`,
`ingresses`, `jobs`, `namespaces`, `nodes`, `notifications`,
`persistent-volumes`, `pods`, `prometheus`, `pvcs`, `replica-sets`, `secrets`,
`service-pods`, `services` and `stateful-sets`.

## Kubernetes Client Logging

The Kubernetes client libraries do not log through the settings above. They
log through klog, whose verbosity is a separate number from `0` to `9`. At
`0`, only the messages the client libraries log unconditionally appear. Higher
values add progressively more detail about the requests they make to the
Kubernetes API.

Example to set the verbosity level to 4:

```yaml
logging:
  kubernetes: 4
```

The `-v`/`--v` command line flag sets the same verbosity and takes precedence
over the configuration file:

```bash
icinga-kubernetes --v=4
icinga-kubernetes -v 4
```

Each systemd instance is configured through its environment file, so set
`ICINGA_FOR_KUBERNETES_LOGGING_KUBERNETES` there rather than passing a command
line flag.

## Namespace Filtering

By default, Icinga for Kubernetes synchronizes the resources of all namespaces.
Limit this with either a list of namespaces to include or a list of namespaces
to exclude:

```yaml
namespaces:
  include:
    - production
    - staging
```

```yaml
namespaces:
  exclude:
    - testing
```

Only the listed namespaces, or all but the listed ones, and their resources
are synchronized. Cluster-scoped resources, i.e. nodes and persistent volumes,
are always synchronized completely. When the filter changes, the database is
brought in line with it on the next start: objects of namespaces that are no
longer synchronized are deleted, along with their favorites and container logs,
which are not restored if the namespace is synchronized again. Events are kept
until they expire.

### Permissions

The example deployment grants Icinga for Kubernetes read access to the whole
cluster. With `include`, it can be limited to the included namespaces.
Resources that Icinga for Kubernetes may not read are skipped:

* A warning is logged when a resource may not be listed and watched in a
  namespace or cluster-wide, and an info message once it is permitted again.
  For container logs, a warning is logged once for each namespace whose logs
  may not be read.
* Skipped resources are picked up within about a minute as they are
  permitted, container logs within five minutes, without a restart.
* Objects of skipped resources that are already in the database are deleted
  on startup, as if their namespaces were filtered out (see above).
  Events are not deleted, but kept until they expire.

Only getting the `kube-system` namespace itself is required, since its UID
identifies the cluster. Without it, Icinga for Kubernetes does not start.

The following grants everything for `include: [production]`:

```yaml
# Cluster-scoped resources can only be granted through a ClusterRole.
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: icinga-for-kubernetes
rules:
  - apiGroups: [ "" ]
    resources: [ "namespaces", "nodes", "persistentvolumes" ]
    verbs: [ "get", "list", "watch" ]

---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: icinga-for-kubernetes
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: icinga-for-kubernetes
subjects:
  - kind: ServiceAccount
    name: icinga-for-kubernetes
    namespace: icinga

---
# One Role and RoleBinding per included namespace.
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: icinga-for-kubernetes
  namespace: production
rules:
  - apiGroups: [ "*" ]
    resources: [ "*" ]
    verbs: [ "get", "list", "watch" ]

---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: icinga-for-kubernetes
  namespace: production
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: icinga-for-kubernetes
subjects:
  - kind: ServiceAccount
    name: icinga-for-kubernetes
    namespace: icinga
```

If no Prometheus URL is configured, Icinga for Kubernetes looks for Prometheus
by listing the services in the `monitoring` namespace. If it may not, set the
URL in the [Prometheus configuration](#prometheus-configuration).

With `exclude`, Icinga for Kubernetes lists resources across the whole cluster
and needs read access to it, as in the example deployment.

### Limitations

* Only run one instance of Icinga for Kubernetes per cluster. Instances with
  different namespace filters remove each other's data.
* Kubernetes records events about nodes and persistent volumes in the `default`
  namespace, so they are not synchronized if the filter leaves out `default`.
* Grant list and watch together. If a resource may be listed but not watched,
  Icinga for Kubernetes lists it again about once a minute and writes all of
  its objects to the database each time.

## Cluster Name

Icinga for Kubernetes Web shows each cluster by its name. Set it with the
`--cluster-name` command line flag or the `ICINGA_FOR_KUBERNETES_CLUSTER_NAME`
environment variable, not in the configuration file. The flag takes precedence
over the environment variable. If neither is set, the cluster has no name.

```bash
icinga-kubernetes --cluster-name "Production"
```

For systemd instances, the cluster name defaults to the environment file's name,
see [Managing Instances with Environment Files](#managing-instances-with-environment-files).

## Multi-Cluster Support using systemd Instantiated Services

Starting from Icinga for Kubernetes version 0.3.0, multi-cluster support has
been streamlined through systemd instantiated services. This approach allows
you to run Icinga for Kubernetes components outside the Kubernetes clusters
themselves while enabling you to monitor multiple Kubernetes clusters.
By leveraging systemd, you can manage separate instances of Icinga for Kubernetes,
each connecting to a different cluster, without the need to install components
directly inside the clusters.

### Managing Instances with Environment Files

Each instance of Icinga for Kubernetes is managed through an environment
file (.env). These environment files contain the necessary configurations for
connecting to specific Kubernetes clusters. Generally, the key configuration for
each instance is the `KUBECONFIG`, which points to the kubeconfig file for the
relevant cluster. However, it’s also possible to override other configurations
depending on your needs.

The cluster name is typically derived from the environment file name, but you
can override this default behavior using the `ICINGA_FOR_KUBERNETES_CLUSTER_NAME`
variable. This cluster name is used throughout the frontend to identify and
organize the monitoring data associated with that cluster.

### Default Environment

The `default.env` file is the default instance configuration. If you're only
managing a single cluster, you can simply edit this file to configure your
connection to that cluster. The `default.env` file contains the basic settings
needed for the Icinga for Kubernetes daemon to connect to a Kubernetes cluster,
including the `KUBECONFIG` variable, which points to the kubeconfig file for
the cluster.

However, if you’re planning to monitor multiple clusters, you’ll want to create
additional environment files for each additional cluster, as described in the
earlier section.

### Service Configuration

The `/etc/default/icinga-kubernetes` file allows you to control which
Icinga for Kubernetes service instances should be started automatically.
This provides flexibility when managing multiple clusters by defining which
environment files should be used for systemd service instances.

The `AUTOSTART` variable in `/etc/default/icinga-kubernetes` determines which
clusters are automatically started.

The allowed values are:

* **all** (default if empty) – Starts all instances corresponding to environment
  files in `/etc/icinga-kubernetes/`.
* **none** – Prevents automatic startup of any instances.
* **A space-separated list of cluster names** – Starts only the specified
  instances, where each name corresponds to an environment file.

For example, to start only test-cluster and prod-cluster, set:

```bash
AUTOSTART="test-cluster prod-cluster"
```

This will start `icinga-kubernetes@test-cluster` and `icinga-kubernetes@prod-cluster`,
using the configuration from `/etc/icinga-kubernetes/test-cluster.env` and
`/etc/icinga-kubernetes/prod-cluster.env`, respectively.

After modifying this file, you must reload the systemd configuration:

```bash
systemctl daemon-reload
```

If you removed clusters from the `AUTOSTART` list, you may need to manually stop
the corresponding instances before restarting the service:

```bash
systemctl stop icinga-kubernetes@old-cluster
```
