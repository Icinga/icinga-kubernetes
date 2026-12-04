<!-- {% if index %} -->

# Installing Icinga for Kubernetes

![Icinga for Kubernetes](res/icinga-kubernetes-installation.png)

## Using Helm

For deploying Icinga for Kubernetes and its dependencies within a Kubernetes
cluster, the recommended approach is to use our
[Helm charts](https://github.com/Icinga/helm-charts/tree/main/charts/icinga-stack)
to deploy a ready-to-use Icinga stack.

## Alternative Installation Methods

Though any of the Icinga for Kubernetes components can run either inside or
outside Kubernetes clusters, including the database, common setup approaches
include the following:

* All components run inside a Kubernetes cluster.
* All components run outside a Kubernetes cluster.
* Only the Icinga for Kubernetes daemon runs inside a Kubernetes cluster,
  requiring configuration for an external service to connect to the database
  outside the cluster.

### Setting up the Database

Icinga for Kubernetes requires a MySQL (≥8.0), MariaDB (≥10.5), or PostgreSQL
database. Create a dedicated database and login for the daemon. On startup, the daemon
imports the schema into an empty database or applies pending schema migrations.

#### Setting up a MySQL or MariaDB Database

Run these statements as a database administrator and replace `CHANGEME` with a
password for the daemon.

```sql
CREATE DATABASE kubernetes;
CREATE USER 'kubernetes'@'localhost' IDENTIFIED BY 'CHANGEME';
GRANT ALL ON kubernetes.* TO 'kubernetes'@'localhost';
```

#### Setting up a PostgreSQL Database

Make the `citext` extension available on the PostgreSQL server. Some distributions
provide it in the `postgresql-contrib` package.

Run these commands in `psql` as a database administrator. The `\password` command
prompts for a password for the daemon.

```sql
CREATE ROLE kubernetes LOGIN;
\password kubernetes
CREATE DATABASE kubernetes OWNER kubernetes;
```

The daemon creates its tables and other objects in its current schema, typically
`public`. If your database uses custom schema permissions, give the daemon role
`USAGE` and `CREATE` on that schema. If your PostgreSQL service restricts
extension creation, have a database administrator run
`CREATE EXTENSION IF NOT EXISTS citext;` in the `kubernetes` database before
starting the daemon.

If `citext` is installed in a separate schema, put the application schema first in
`search_path` and include the trusted schema that contains `citext`. Set this search
path for both the daemon and Icinga for Kubernetes Web database connections. Grant both
connection roles `USAGE` on the extension schema.

Set `database.type` to `pgsql` and use the PostgreSQL connection settings in the
[daemon configuration](03-Configuration.md#database-configuration).
Configure the Icinga for Kubernetes Web resource to use the same database and schema.

Use a Web module version that converts PostgreSQL `bytea` annotation streams to
strings and supports PostgreSQL binary UUID filters in metric queries. Without stream
conversion, annotations fail to render. Without UUID filter support, node, pod, and
workload metric charts show no data.

### Running Within Kubernetes

Instead of using Helm charts, you can deploy Icinga for Kubernetes using the
[sample configuration](../icinga-kubernetes.example.yml).
First, create a local copy and adjust the database credentials as needed,
and modify the connection configuration if necessary.
The sample configuration provides an overview of general settings,
and all available settings are detailed under [Configuration](03-Configuration.md).

### Running Out-of-Cluster

#### Installing via Package

To install Icinga for Kubernetes outside a Kubernetes cluster, it is recommended
to use prebuilt packages available for all supported platforms from our official
release [repository](https://packages.icinga.com). Follow the steps provided for
your target operating system to set up the repository and install
Icinga for Kubernetes via the `icinga-kubernetes` package.

##### Configuring Icinga for Kubernetes

Icinga for Kubernetes installs its configuration file to
`/etc/icinga-kubernetes/config.yml`, pre-populating most of the settings for a
local setup. Before running Icinga for Kubernetes, adjust the database credentials
and, if necessary, the connection configuration. The configuration file explains
general settings. All available settings can be found under
[Configuration](03-Configuration.md#configuration-via-yaml-file).

The `icinga-kubernetes` package automatically installs the required systemd unit
files to run Icinga for Kubernetes. The service instances are configured via
environment files in `/etc/icinga-kubernetes`. More about the configuration
via environment files can be found under
[Configuration](03-Configuration.md#managing-instances-with-environment-files).

To connect to a Kubernetes cluster, a locally accessible
[kubeconfig](https://kubernetes.io/docs/concepts/configuration/organize-cluster-access-kubeconfig/)
file is needed.

If you're only planning to monitor a single Kubernetes cluster, you can simply
edit `/etc/icinga-kubernetes/default.env`. This file serves as the configuration
for your Icinga for Kubernetes default instance. It contains all the necessary
parameters to connect to your Kubernetes cluster, such as the `KUBECONFIG`
variable pointing to your kubeconfig file. More about the `default.env` file can
be found under [Configuration](03-Configuration.md#default-environment).

##### Configuring multiple Instances of Icinga for Kubernetes for Multi-Cluster Support

If you're planning to monitor multiple Kubernetes clusters, you can add
additional environment files.

**Add a new Instance**:

1. Create a new environment file in `/etc/icinga-kubernetes`. The file name will
   be the instance name for the systemd service. For example `test-cluster.env`
   will start the service instance `icinga-kubernetes@test-cluster`.
2. Set the `KUBECONFIG` environment variable to configure how
   Icinga for Kubernetes can connect to the cluster.
3. Set the `ICINGA_FOR_KUBERNETES_CLUSTER_NAME` environment variable to configure
   the cluster name. If the environment variable is not set the cluster name will
   be the environment file's name.
4. You can add additional environment variables to override the `config.yml`
   ([Available environment variables](03-Configuration.md#configuration-via-environment-variables)).
5. Reload the systemd daemon with `systemctl daemon-reload` to recognize the new
   cluster configs.

An example `test-cluster.env` file could look like the following:

```bash
KUBECONFIG=$HOME/.kube/config
ICINGA_FOR_KUBERNETES_CLUSTER_NAME="Test Cluster"
ICINGA_FOR_KUBERNETES_PROMETHEUS_URL=http://localhost:9090
```

**Remove Instance**:

1. If running, stop the service instance manually. For `test-cluster` it would be
   `systemctl stop icinga-kubernetes@test-cluster`.
2. Remove the corresponding environment file from `/etc/icinga-kubernetes`.
3. Reload the systemd daemon with `systemctl daemon-reload` to make sure the
   daemon forgets the file.
4. Optionally, remove the cluster's data from the database as described in
   [Removing a Cluster](04-Commands.md#removing-a-cluster).

!!! Warning

    If you stop the service without removing the environment file, the instance
    will restart when the service is restarted.

    If you remove the environment file without stopping the instance, the instance
    will try to restart and fail when the service is restarted.

You can also explicitly define which environment files should be used to start
service instances. For this, you can adjust the `/etc/default/icinga-kubernetes`
file. More about this can be found under [Configuration](03-Configuration.md#service-configuration).

##### Running Icinga for Kubernetes

After configuring, please run the following command to enable and start all
configured Icinga for Kubernetes service instances:

```bash
systemctl enable --now icinga-kubernetes
```

##### Stopping Icinga for Kubernetes

The following command will stop all running Icinga for Kubernetes service instances:

```bash
systemctl stop icinga-kubernetes
```

#### Using a Container

Before running Icinga for Kubernetes, create a local `config.yml` using
[the sample configuration](../config.example.yml), adjust the database
credentials and, if necessary, the connection configuration. The configuration
file explains general settings. All available settings can be found under
[Configuration](03-Configuration.md).

With locally accessible [kubeconfig](https://kubernetes.io/docs/concepts/configuration/organize-cluster-access-kubeconfig/)
and `config.yml` files, run the `icinga/icinga-kubernetes` image using a container
runtime of your choice, e.g. Docker:

```bash
export KUBECONFIG=$HOME/.kube/config
export ICINGA_KUBERNETES_CONFIG=./config.yml
docker run --rm -v $ICINGA_KUBERNETES_CONFIG:/config.yml -v $KUBECONFIG:/.kube/config icinga/icinga-kubernetes
```

#### From Source

##### Using `go install`

You can build and install `icinga-kubernetes` as follows:

```bash
go install github.com/icinga/icinga-kubernetes@latest
```

This should place the `icinga-kubernetes` binary in your configured `$GOBIN`
path which defaults to `$GOPATH/bin` or `$HOME/go/bin` if the `GOPATH`
environment variable is not set.

##### Build from Source

Download or clone the source and run the following command from the source's root directory.

```bash
go build -o icinga-kubernetes cmd/icinga-kubernetes/main.go
```

##### Configuring Icinga for Kubernetes

Before running Icinga for Kubernetes, create a local `config.yml` using
[the sample configuration](../config.example.yml), adjust the database credentials
and, if necessary, the connection configuration. The configuration file explains
general settings. All available settings can be found under
[Configuration](03-Configuration.md).

##### Running Icinga for Kubernetes

With locally accessible [kubeconfig](https://kubernetes.io/docs/concepts/configuration/organize-cluster-access-kubeconfig/)
and `config.yml` files, `icinga-kubernetes` can be executed by running:

```bash
icinga-kubernetes -config /path/to/config.yml
```

### Kubernetes Access Control Requirements

Icinga for Kubernetes requires the following read-only permissions on all
resources within a Kubernetes cluster:

* **get**: Allows to retrieve details of resources.
* **list**: Allows to list all instances of resources.
* **watch**: Allows to watch for changes to resources.

You can grant these permissions by creating a `ClusterRole` with the necessary
rules and binding it to an appropriate service account or user. Below is an
example `ClusterRole` configuration:

```
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: icinga-for-kubernetes
rules:
  - apiGroups: [ "*" ]
    resources: [ "*" ]
    verbs: [ "get", "list", "watch" ]
```

A complete example of the Kubernetes RBAC configuration is included in the
[sample configuration](../icinga-kubernetes.example.yml). As a result, you don't
need to manually configure access when deploying Icinga for Kubernetes using the
sample configuration or our [Helm charts](https://github.com/Icinga/helm-charts/tree/main/charts/icinga-stack).

**When running Icinga for Kubernetes outside of a Kubernetes cluster,
it is required to connect as a user with the necessary permissions.**

### Installing Icinga for Kubernetes Web

With Icinga for Kubernetes and the database fully set up, you have completed the
instructions here and can proceed to
[installing Icinga for Kubernetes Web](https://icinga.com/docs/icinga-kubernetes-web/latest/doc/02-Installation/)
which connects to the database to display and work with the monitoring data.

## Upgrading an Existing Installation

Stop all daemon instances that share the database and back up the database before
upgrading. Start one upgraded instance and wait for its schema migration to finish
before starting the other instances. Use a version of Icinga for Kubernetes Web that
supports the upgraded schema.

The MySQL and MariaDB migration to schema version `v0.5.0` recreates the annotation,
label, and service selector tables. The daemon repopulates these tables as it
synchronizes Kubernetes resources.

To switch from MySQL or MariaDB to PostgreSQL, set up a new PostgreSQL database and
point the daemon and Web module at it. The daemon creates the schema and synchronizes
the current Kubernetes resources. Schema migrations apply within the configured
database engine. Data such as historical metrics and saved settings remains in the
original database.
<!-- {% endif %} -->
