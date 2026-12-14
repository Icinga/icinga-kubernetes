package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	stdsync "sync"
	"syscall"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"github.com/icinga/icinga-go-library/config"
	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/logging"
	"github.com/icinga/icinga-go-library/periodic"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-go-library/utils"
	"github.com/icinga/icinga-kubernetes/internal/cache"
	"github.com/icinga/icinga-kubernetes/internal/cluster"
	"github.com/icinga/icinga-kubernetes/internal/com"
	"github.com/icinga/icinga-kubernetes/internal/daemon"
	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
	"github.com/icinga/icinga-kubernetes/internal/metrics"
	"github.com/icinga/icinga-kubernetes/internal/notifications"
	"github.com/icinga/icinga-kubernetes/internal/schema"
	"github.com/icinga/icinga-kubernetes/internal/sync"
	"github.com/okzk/sdnotify"
	"github.com/pkg/errors"
	promapi "github.com/prometheus/client_golang/api"
	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/spf13/pflag"
	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	kclientcmd "k8s.io/client-go/tools/clientcmd"
	ktransport "k8s.io/client-go/transport"
	"k8s.io/klog/v2"
)

func main() {
	var glue daemon.ConfigFlagGlue
	var showVersion bool
	var clusterName string
	var removeClusterUuids uuidSliceValue

	// The Kubernetes client libraries log through klog, so keep its flags on our command line
	// to let -v and friends control their output. Our own code logs via icinga-go-library.
	klogFlags := flag.NewFlagSet("klog", flag.ContinueOnError)
	klog.InitFlags(klogFlags)
	pflag.CommandLine.AddGoFlagSet(klogFlags)

	pflag.BoolVar(&showVersion, "version", false, "print version and exit")
	pflag.StringVar(&glue.Config, "config", "", fmt.Sprintf("path to the config file (default: %s)", daemon.DefaultConfigPath))
	pflag.StringVar(&clusterName, "cluster-name", "", "name of the current cluster")
	pflag.Var(&removeClusterUuids, "remove-cluster", "remove clusters from the database by UUID (repeatable or comma-separated)")

	loadingRules := kclientcmd.NewDefaultClientConfigLoadingRules()
	loadingRules.DefaultClientConfig = &kclientcmd.DefaultClientConfig
	pflag.StringVar(&loadingRules.ExplicitPath, "kubeconfig", "", "Path to a kubeconfig. Only required if out-of-cluster")

	overrides := &kclientcmd.ConfigOverrides{}
	kflags := kclientcmd.RecommendedConfigOverrideFlags("")
	kflags.ContextOverrideFlags.Namespace = kclientcmd.FlagInfo{}
	kclientcmd.BindOverrideFlags(overrides, pflag.CommandLine, kflags)

	pflag.Parse()

	if showVersion {
		daemon.Version.Print("Icinga for Kubernetes")
		os.Exit(0)
	}

	var cfg daemon.Config

	if err := config.Load(&cfg, config.LoadOptions{
		Flags:      glue,
		EnvOptions: config.EnvOptions{Prefix: "ICINGA_FOR_KUBERNETES_"},
	}); err != nil {
		utils.PrintErrorThenExit(errors.Wrap(err, "cannot load configuration"), 1)
	}

	logs, err := logging.NewLoggingFromConfig("Icinga for Kubernetes", cfg.Logging.Config)
	if err != nil {
		utils.PrintErrorThenExit(errors.Wrap(err, "cannot configure logging"), 1)
	}

	logger := logs.GetLogger()

	if len(removeClusterUuids.Value()) == 0 {
		logger.Infow("Starting Icinga for Kubernetes", zap.String("version", daemon.Version.Version))
	}

	// An explicit -v/--v on the command line wins over the config file.
	if !pflag.CommandLine.Changed("v") {
		if err := pflag.CommandLine.Set("v", strconv.Itoa(int(cfg.Logging.Kubernetes))); err != nil {
			logger.Fatalw("Cannot set Kubernetes logging verbosity", logging.Error(err))
		}
	}

	dbLog := logs.GetChildLogger("database")

	db, err := kdatabase.NewFromConfig(&cfg.Database, dbLog)
	if err != nil {
		logger.Fatalw("Cannot create database", logging.Error(err))
	}
	defer func() { _ = db.Close() }()

	logger.Infow("Connecting to database", zap.String("address", db.GetAddr()))
	if err := db.Ping(); err != nil {
		logger.Fatalw("Cannot connect to database", logging.Error(err))
	}

	if len(removeClusterUuids.Value()) != 0 {
		clusterRemovalLogger := logs.GetChildLogger("cluster-removal")

		for _, u := range removeClusterUuids.Value() {
			clusterRemovalLogger.Infow("Removing cluster", zap.String("uuid", u.String()))
			if err := removeCluster(context.Background(), db, clusterRemovalLogger, u); err != nil {
				clusterRemovalLogger.Fatalw("Cannot remove cluster", zap.String("uuid", u.String()), logging.Error(err))
			}
		}

		return
	}

	kconfig, err := kclientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, overrides).ClientConfig()
	if err != nil {
		if kclientcmd.IsEmptyConfig(err) {
			logger.Fatal(
				"No configuration provided: set KUBECONFIG environment variable or --kubeconfig CLI flag to" +
					" a kubeconfig file with cluster access configured")
		}

		logger.Fatalw("Cannot configure Kubernetes client", logging.Error(err))
	}

	if serverName, ok := os.LookupEnv("KUBERNETES_SERVER"); ok {
		kconfig.Host = serverName
	}

	kconfig.QPS, kconfig.Burst = cfg.RateLimit.QPS, cfg.RateLimit.Burst

	clientset, err := kubernetes.NewForConfig(kconfig)
	if err != nil {
		logger.Fatalw("Cannot create Kubernetes clientset", logging.Error(err))
	}

	logger.Infow("Using Kubernetes API server", zap.String("host", kconfig.Host))

	if err := daemon.ApplySchema(context.Background(), db.DB, dbLog); err != nil {
		logger.Fatalw("Cannot apply database schema", logging.Error(err))
	}

	if level, err := db.SetUpReplaceIsolation(context.Background()); err != nil {
		dbLog.Warnw("Cannot check binary logging, replacing rows at the default isolation level", logging.Error(err))
	} else if level == sql.LevelDefault {
		dbLog.Warn("Statement-based binary logging rules out READ COMMITTED," +
			" replacing rows at the default isolation level, which deadlocks more often")
	}

	if clusterName == "" {
		clusterName = os.Getenv("ICINGA_FOR_KUBERNETES_CLUSTER_NAME")
	}

	namespaceName := "kube-system"
	ns, err := clientset.CoreV1().Namespaces().Get(context.TODO(), namespaceName, v1.GetOptions{})
	if err != nil {
		logger.Fatalw(
			"Cannot retrieve namespace",
			zap.String("namespace", namespaceName),
			zap.String("cluster", clusterName),
			logging.Error(err),
		)
	}

	clusterInstance := &schema.Cluster{
		Uuid: schema.EnsureUUID(ns.UID),
		Name: types.MakeString(clusterName, types.TransformEmptyStringToNull),
	}

	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stop()
	// Stop catching the signals once the first one arrives, so that a second
	// one ends the process right away if the shutdown hangs.
	context.AfterFunc(sigCtx, func() {
		logger.Infow("Shutting down", logging.Error(context.Cause(sigCtx)))
		stop()
	})

	g, ctx := errgroup.WithContext(cluster.NewClusterUuidContext(sigCtx, clusterInstance.Uuid))

	stmt, _ := db.BuildUpsertStmt(clusterInstance)
	if _, err := db.NamedExecContext(ctx, stmt, clusterInstance); err != nil {
		logger.Errorw("Cannot update cluster", logging.Error(err))
	}

	if _, err := db.ExecContext(
		ctx,
		db.Rebind(`DELETE FROM "kubernetes_instance" WHERE "cluster_uuid" = ?`),
		clusterInstance.Uuid,
	); err != nil && sigCtx.Err() == nil {
		logger.Fatalw("Cannot delete instance", logging.Error(err))
	}
	// ,omitempty
	var kubernetesVersion string
	var kubernetesHeartbeat time.Time
	instanceId := uuid.New()
	defer periodic.Start(ctx, 55*time.Second, func(tick periodic.Tick) {
		version, err := clientset.Discovery().ServerVersion()
		if err == nil {
			kubernetesVersion = version.GitVersion
			kubernetesHeartbeat = tick.Time
		}

		var message types.String
		if err != nil {
			message = types.MakeString(err.Error())
		}

		instance := schema.Instance{
			Uuid:                   types.MakeUUID(instanceId),
			ClusterUuid:            clusterInstance.Uuid,
			Version:                daemon.Version.Version,
			KubernetesVersion:      types.MakeString(kubernetesVersion, types.TransformEmptyStringToNull),
			KubernetesHeartbeat:    types.UnixMilli(kubernetesHeartbeat),
			KubernetesApiReachable: types.MakeBool(err == nil),
			Message:                message,
			Heartbeat:              types.UnixMilli(tick.Time),
		}

		stmt, _ := db.BuildUpsertStmt(instance)

		if _, err := db.NamedExecContext(ctx, stmt, instance); err != nil {
			logger.Errorw("Cannot update instance", logging.Error(err))
		}
	}, periodic.Immediate()).Stop()

	if err := daemon.SyncNotificationsConfig(
		ctx, db.DB, &cfg.Notifications, clusterInstance.Uuid,
	); err != nil && sigCtx.Err() == nil {
		logger.Fatalw("Cannot sync notifications configuration", logging.Error(err))
	}

	if cfg.Notifications.Url != "" {
		logger.Infow("Sending notifications", zap.String("url", cfg.Notifications.Url))

		nclient, err := notifications.NewClient(
			"icinga-kubernetes/"+daemon.Version.Version,
			cfg.Notifications,
			db.DB,
			logs.GetChildLogger("notifications"),
			clusterName,
		)
		if err != nil {
			logger.Fatalw("Cannot create notifications client", logging.Error(err))
		}

		defer periodic.Start(ctx, time.Hour, func(tick periodic.Tick) {
			nclient.CloseOrphanedIncidents(ctx, clusterInstance.Uuid)
		}, periodic.Immediate()).Stop()

		nodeUpserts := cache.Multiplexers().Nodes().UpsertEvents().Out()
		daemonSetUpserts := cache.Multiplexers().DaemonSets().UpsertEvents().Out()
		statefulSetUpserts := cache.Multiplexers().StatefulSets().UpsertEvents().Out()
		deploymentUpserts := cache.Multiplexers().Deployments().UpsertEvents().Out()
		replicaSetUpserts := cache.Multiplexers().ReplicaSets().UpsertEvents().Out()
		podUpserts := cache.Multiplexers().Pods().UpsertEvents().Out()

		g.Go(func() error {
			return nclient.Stream(ctx, nodeUpserts)
		})

		g.Go(func() error {
			return nclient.Stream(ctx, daemonSetUpserts)
		})

		g.Go(func() error {
			return nclient.Stream(ctx, statefulSetUpserts)
		})

		g.Go(func() error {
			return nclient.Stream(ctx, deploymentUpserts)
		})

		g.Go(func() error {
			return nclient.Stream(ctx, replicaSetUpserts)
		})

		g.Go(func() error {
			return nclient.Stream(ctx, podUpserts)
		})
	}

	factory, err := sync.NewFactory(clientset, cfg.Namespaces.Include, cfg.Namespaces.Exclude)
	if err != nil {
		logger.Fatalw("Cannot create informer factories", logging.Error(err))
	}

	podEvents := cache.Multiplexers().Pods().UpsertEvents().Out()
	podDeletes := cache.Multiplexers().Pods().DeleteEvents().Out()
	serviceEvents := cache.Multiplexers().Services().UpsertEvents().Out()

	g.Go(func() error {
		s := sync.NewServicePodSync(
			db,
			factory.Services(),
			factory.Pods(),
			logs.GetChildLogger("service-pods"),
			podEvents,
			podDeletes,
			serviceEvents,
		)

		return s.Run(ctx)
	})

	if err := daemon.SyncPrometheusConfig(ctx, db.DB, &cfg.Prometheus, clusterInstance.Uuid); err != nil {
		logger.Errorw("Cannot sync prometheus config", logging.Error(err))
	}

	if cfg.Prometheus.Url == "" {
		if err := daemon.AutoDetectPrometheus(ctx, clientset, &cfg.Prometheus); err != nil {
			logger.Errorw("Cannot auto-detect prometheus", logging.Error(err))
		}
	}

	if cfg.Prometheus.Url != "" {
		var transport http.RoundTripper = com.NewTransport(cfg.Prometheus.Insecure == "true")

		if cfg.Prometheus.Username != "" {
			transport = com.NewBasicAuthTransport(transport, cfg.Prometheus.Username, cfg.Prometheus.Password)
		} else if cfg.Prometheus.Token != "" || cfg.Prometheus.TokenFile != "" {
			transport, err = ktransport.NewBearerAuthWithRefreshRoundTripper(
				strings.TrimSpace(cfg.Prometheus.Token),
				cfg.Prometheus.TokenFile,
				transport,
			)
			if err != nil {
				logger.Fatalw("Cannot create Prometheus bearer token transport", logging.Error(err))
			}
		}

		promClient, err := promapi.NewClient(promapi.Config{
			Address:      cfg.Prometheus.Url,
			RoundTripper: transport,
		})
		if err != nil {
			logger.Fatalw("Cannot create Prometheus client", logging.Error(err))
		}

		promApiClient := promv1.NewAPI(promClient)
		promMetricSync := metrics.NewPromMetricSync(
			promApiClient,
			db.DB,
			logs.GetChildLogger("prometheus"),
			metrics.NamespaceMatcher(cfg.Namespaces.Include, cfg.Namespaces.Exclude),
		)

		g.Go(func() error {
			return promMetricSync.Nodes(ctx, factory.Nodes())
		})

		g.Go(func() error {
			return promMetricSync.Pods(ctx, factory.Pods())
		})
	}

	g.Go(func() error {
		c := sync.NewController(db, factory.Namespaces(), logs.GetChildLogger("namespaces"), schema.NewNamespace)

		return c.Run(ctx)
	})

	multiplexWg := stdsync.WaitGroup{}
	multiplexWg.Add(1)
	g.Go(func() error {
		forward := forwardUpsertsForNotifications(cache.Multiplexers().Nodes(), cfg.Notifications.Url)
		multiplexWg.Done()

		c := sync.NewController(db, factory.Nodes(), logs.GetChildLogger("nodes"), schema.NewNode)

		return c.Run(ctx, forward...)
	})

	containerPodUpserts := cache.Multiplexers().Pods().UpsertEvents().Out()
	containerPodDeletes := cache.Multiplexers().Pods().DeleteEvents().Out()

	multiplexWg.Add(1)
	g.Go(func() error {
		forward := []sync.Feature{
			sync.WithOnUpsert(database.OnSuccessSendTo(cache.Multiplexers().Pods().UpsertEvents().In())),
			sync.WithOnDelete(database.OnSuccessSendTo(cache.Multiplexers().Pods().DeleteEvents().In())),
		}
		multiplexWg.Done()

		sync.SyncContainers(
			ctx,
			db,
			g,
			clientset,
			logs.GetChildLogger("container-logs"),
			cfg.ContainerLogs,
			containerPodUpserts,
			containerPodDeletes,
		)

		f := schema.NewPodFactory(clientset)
		c := sync.NewController(db, factory.Pods(), logs.GetChildLogger("pods"), f.New)

		return c.Run(ctx, forward...)
	})

	multiplexWg.Add(1)
	g.Go(func() error {
		forward := forwardUpsertsForNotifications(cache.Multiplexers().Deployments(), cfg.Notifications.Url)
		multiplexWg.Done()

		c := sync.NewController(db, factory.Deployments(), logs.GetChildLogger("deployments"), schema.NewDeployment)

		return c.Run(ctx, forward...)
	})

	multiplexWg.Add(1)
	g.Go(func() error {
		forward := forwardUpsertsForNotifications(cache.Multiplexers().DaemonSets(), cfg.Notifications.Url)
		multiplexWg.Done()

		c := sync.NewController(db, factory.DaemonSets(), logs.GetChildLogger("daemon-sets"), schema.NewDaemonSet)

		return c.Run(ctx, forward...)
	})

	multiplexWg.Add(1)
	g.Go(func() error {
		forward := forwardUpsertsForNotifications(cache.Multiplexers().ReplicaSets(), cfg.Notifications.Url)
		multiplexWg.Done()

		c := sync.NewController(db, factory.ReplicaSets(), logs.GetChildLogger("replica-sets"), schema.NewReplicaSet)

		return c.Run(ctx, forward...)
	})

	multiplexWg.Add(1)
	g.Go(func() error {
		forward := forwardUpsertsForNotifications(cache.Multiplexers().StatefulSets(), cfg.Notifications.Url)
		multiplexWg.Done()

		c := sync.NewController(db, factory.StatefulSets(), logs.GetChildLogger("stateful-sets"), schema.NewStatefulSet)

		return c.Run(ctx, forward...)
	})

	multiplexWg.Add(1)
	g.Go(func() error {
		forward := []sync.Feature{
			sync.WithOnUpsert(database.OnSuccessSendTo(cache.Multiplexers().Services().UpsertEvents().In())),
		}
		multiplexWg.Done()

		c := sync.NewController(db, factory.Services(), logs.GetChildLogger("services"), schema.NewService)

		return c.Run(ctx, forward...)
	})

	g.Go(func() error {
		c := sync.NewController(db, factory.EndpointSlices(), logs.GetChildLogger("endpoints"), schema.NewEndpointSlice)

		return c.Run(ctx)
	})

	g.Go(func() error {
		c := sync.NewController(db, factory.Secrets(), logs.GetChildLogger("secrets"), schema.NewSecret)

		return c.Run(ctx)
	})

	g.Go(func() error {
		c := sync.NewController(db, factory.ConfigMaps(), logs.GetChildLogger("config-maps"), schema.NewConfigMap)

		return c.Run(ctx)
	})

	g.Go(func() error {
		c := sync.NewController(db, factory.Events(), logs.GetChildLogger("events"), schema.NewEvent)

		return c.Run(ctx, sync.WithNoDelete(), sync.WithNoWarmup())
	})

	g.Go(func() error {
		c := sync.NewController(db, factory.PersistentVolumeClaims(), logs.GetChildLogger("pvcs"), schema.NewPvc)

		return c.Run(ctx)
	})

	g.Go(func() error {
		c := sync.NewController(db, factory.PersistentVolumes(), logs.GetChildLogger("persistent-volumes"), schema.NewPersistentVolume)

		return c.Run(ctx)
	})

	g.Go(func() error {
		c := sync.NewController(db, factory.Jobs(), logs.GetChildLogger("jobs"), schema.NewJob)

		return c.Run(ctx)
	})

	g.Go(func() error {
		c := sync.NewController(db, factory.CronJobs(), logs.GetChildLogger("cron-jobs"), schema.NewCronJob)

		return c.Run(ctx)
	})

	g.Go(func() error {
		c := sync.NewController(db, factory.Ingresses(), logs.GetChildLogger("ingresses"), schema.NewIngress)

		return c.Run(ctx)
	})

	g.Go(func() error {
		multiplexWg.Wait()

		logger.Debug("Starting multiplexers")

		return cache.Multiplexers().Run(ctx)
	})

	cleanup := kdatabase.NewCleanup(db)

	g.Go(func() error {
		return cleanup.PeriodicCleanup(ctx, &kdatabase.DefaultCleaner{
			Table:       "event",
			PK:          []string{"uuid"},
			Column:      "created",
			ClusterUuid: cluster.ClusterUuidFromContext(ctx),
		})
	})

	g.Go(func() error {
		return cleanup.PeriodicCleanup(ctx, &kdatabase.DefaultCleaner{
			Table:       "prometheus_cluster_metric",
			PK:          []string{"cluster_uuid", "timestamp", "category", "name"},
			Column:      "timestamp",
			ClusterUuid: cluster.ClusterUuidFromContext(ctx),
		})
	})

	g.Go(func() error {
		return cleanup.PeriodicCleanup(ctx, &kdatabase.DefaultCleaner{
			Table:  "prometheus_node_metric",
			PK:     []string{"node_uuid", "timestamp", "category", "name"},
			Column: "timestamp",
		})
	})

	g.Go(func() error {
		return cleanup.PeriodicCleanup(ctx, &kdatabase.DefaultCleaner{
			Table:  "prometheus_pod_metric",
			PK:     []string{"pod_uuid", "timestamp", "category", "name"},
			Column: "timestamp",
		})
	})

	g.Go(func() error {
		return cleanup.PeriodicCleanup(ctx, &kdatabase.DefaultCleaner{
			Table:  "prometheus_container_metric",
			PK:     []string{"container_uuid", "timestamp", "category", "name"},
			Column: "timestamp",
		})
	})

	g.Go(func() error {
		return cleanup.PeriodicCleanup(
			ctx,
			&kdatabase.DefaultCleaner{
				Table:  "container_log",
				PK:     []string{"container_uuid", "chunk_start"},
				Column: "last_update",
				Unit:   time.Nanosecond,
			},
			kdatabase.WithInterval(time.Minute),
			kdatabase.WithRetention(sync.ContainerLogRetention),
		)
	})

	// Every kind synced without WithNoDelete() is soft-deleted, so it
	// needs a deleted column in the schema and an entry in this list.
	// Otherwise, its soft delete fails, or its rows are never purged.
	for _, entity := range []database.Entity{
		&schema.ConfigMap{},
		&schema.CronJob{},
		&schema.DaemonSet{},
		&schema.Deployment{},
		&schema.EndpointSlice{},
		&schema.Ingress{},
		&schema.Job{},
		&schema.Namespace{},
		&schema.Node{},
		&schema.PersistentVolume{},
		&schema.Pod{},
		&schema.Pvc{},
		&schema.ReplicaSet{},
		&schema.Secret{},
		&schema.Service{},
		&schema.StatefulSet{},
	} {
		g.Go(func() error {
			return cleanup.PeriodicCleanup(
				ctx,
				&kdatabase.CascadeCleaner{
					Entity:      entity,
					Column:      "deleted",
					ClusterUuid: cluster.ClusterUuidFromContext(ctx),
				},
				kdatabase.WithInterval(time.Minute),
				kdatabase.WithRetention(5*time.Minute),
			)
		})
	}

	// When started by systemd, NOTIFY_SOCKET is set by systemd for Type=notify
	// supervised services, which was the default setting for the Icinga for Kubernetes
	// service before switching to Type=simple. For Type=notify, we need to tell
	// systemd that Icinga for Kubernetes finished starting up.
	_ = sdnotify.Ready()

	if err := g.Wait(); err != nil && sigCtx.Err() == nil {
		logger.Fatalw("Cannot run Icinga for Kubernetes", logging.Error(err))
	}
}

// removeCluster deletes the cluster with the given UUID and all data that references it from db.
func removeCluster(ctx context.Context, db *kdatabase.DB, logger *logging.Logger, clusterUuid types.UUID) error {
	type uuidColumn struct {
		Uuid types.UUID
	}

	// Check whether a cluster entry exists for the given UUID at all.
	// A missing cluster entry only produces a warning so that a rerun can
	// remove the resources an interrupted removal left behind. Data of
	// resources that are already removed, such as pod conditions, can't be
	// found anymore and stays in the database.
	selectQuery := db.Rebind(db.BuildSelectStmt(&schema.Cluster{}, uuidColumn{}) + ` WHERE "uuid" = ?`)

	var clusterUuids []types.UUID
	if err := db.SelectContext(ctx, &clusterUuids, selectQuery, clusterUuid); err != nil {
		return database.CantPerformQuery(err, selectQuery)
	}

	if len(clusterUuids) == 0 {
		logger.Warnw(
			"No cluster entry exists for UUID, trying to remove any remaining data of that cluster anyway",
			zap.String("uuid", clusterUuid.String()),
		)
	}

	if err := db.DeleteStreamedCascading(ctx, &schema.Cluster{}, utils.ChanFromSlice([]any{clusterUuid})); err != nil {
		return errors.Wrap(err, "cannot remove cluster rows")
	}

	logger.Infow("Removed cluster", zap.String("uuid", clusterUuid.String()))

	return nil
}

// uuidSliceValue is a pflag.Value that collects UUIDs from a flag that may be
// repeated and may hold a comma-separated list. Invalid UUIDs are rejected
// while the flags are parsed.
type uuidSliceValue struct {
	values []types.UUID
}

// Set implements pflag.Value. It parses val as a comma-separated list of UUIDs
// and appends those not yet collected by this or previous calls.
func (s *uuidSliceValue) Set(val string) error {
	for uuidStr := range strings.SplitSeq(val, ",") {
		u, err := uuid.Parse(strings.TrimSpace(uuidStr))
		if err != nil {
			return err
		}

		uu := types.MakeUUID(u)

		if !slices.Contains(s.values, uu) {
			s.values = append(s.values, uu)
		}
	}

	return nil
}

// Type implements pflag.Value.
func (s *uuidSliceValue) Type() string {
	return "uuidSlice"
}

// String implements pflag.Value.
func (s *uuidSliceValue) String() string {
	var uuidStrs []string
	for _, u := range s.values {
		uuidStrs = append(uuidStrs, u.String())
	}

	if len(uuidStrs) == 0 {
		return ""
	}

	return "[" + strings.Join(uuidStrs, " ") + "]"
}

// Value returns a copy of the parsed UUIDs.
func (s *uuidSliceValue) Value() []types.UUID {
	return slices.Clone(s.values)
}

// forwardUpsertsForNotifications returns sync features that forward upserted
// entities to mux for Icinga Notifications, or nil if url is empty.
// It registers an input channel on mux, so call it before mux starts.
func forwardUpsertsForNotifications(mux cache.EventsMultiplexer, url string) []sync.Feature {
	if url == "" {
		return nil
	}

	return []sync.Feature{sync.WithOnUpsert(database.OnSuccessSendTo(mux.UpsertEvents().In()))}
}
