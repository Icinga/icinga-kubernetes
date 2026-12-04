CREATE EXTENSION IF NOT EXISTS citext;

CREATE DOMAIN bytea16 AS bytea CHECK (octet_length(VALUE) = 16);

CREATE TYPE boolenum AS ENUM ('n', 'y');
CREATE TYPE image_pull_policy AS ENUM ('Always', 'Never', 'IfNotPresent');
CREATE TYPE concurrency_policy AS ENUM ('Allow', 'Forbid', 'Replace');
CREATE TYPE container_state AS ENUM ('Waiting', 'Running', 'Terminated');
CREATE TYPE icinga_state AS ENUM ('pending', 'ok', 'warning', 'critical', 'unknown');
CREATE TYPE update_strategy AS ENUM ('RollingUpdate', 'OnDelete');
CREATE TYPE resource_condition_status AS ENUM ('true', 'false', 'unknown');
CREATE TYPE address_type AS ENUM ('IPv4', 'IPv6', 'FQDN');
CREATE TYPE protocol AS ENUM ('TCP', 'UDP', 'SCTP');

-- Search filters use LIKE and NOT LIKE on numeric and enum columns. The daemon
-- also uses LIKE to find configuration keys by prefix.
CREATE FUNCTION anynonarrayliketext(anynonarray, text)
  RETURNS bool
  LANGUAGE sql
  STABLE
  STRICT
  PARALLEL SAFE
  AS $$ SELECT $1::text LIKE $2 $$;
CREATE OPERATOR ~~ (LEFTARG=anynonarray, RIGHTARG=text, PROCEDURE=anynonarrayliketext);

CREATE FUNCTION anynonarraynotliketext(anynonarray, text)
  RETURNS bool
  LANGUAGE sql
  STABLE
  STRICT
  PARALLEL SAFE
  AS $$ SELECT NOT ($1 LIKE $2) $$;
CREATE OPERATOR !~~ (LEFTARG=anynonarray, RIGHTARG=text, PROCEDURE=anynonarraynotliketext);

CREATE TABLE cluster (
  uuid bytea16 NOT NULL,
  name citext,

  CONSTRAINT pk_cluster PRIMARY KEY (uuid)
);

CREATE TABLE annotation (
  uuid bytea16 NOT NULL,
  resource_uuid bytea16 NOT NULL,
  name citext NOT NULL,
  value bytea NOT NULL,

  CONSTRAINT pk_annotation PRIMARY KEY (uuid)
);

CREATE INDEX idx_annotation_resource_uuid ON annotation (resource_uuid);
COMMENT ON INDEX idx_annotation_resource_uuid IS 'Filter for annotations of a resource';

CREATE TABLE label (
  uuid bytea16 NOT NULL,
  resource_uuid bytea16 NOT NULL,
  name citext NOT NULL,
  value citext NOT NULL,

  CONSTRAINT pk_label PRIMARY KEY (uuid)
);

CREATE INDEX idx_label_resource_uuid ON label (resource_uuid);
COMMENT ON INDEX idx_label_resource_uuid IS 'Filter for labels of a resource';

CREATE TABLE config_map (
  uuid bytea16 NOT NULL,
  cluster_uuid bytea16 NOT NULL,
  namespace citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  resource_version varchar(255) NOT NULL,
  immutable boolenum NOT NULL,
  created bigint NOT NULL,
  deleted bigint,

  CONSTRAINT pk_config_map PRIMARY KEY (uuid)
);

CREATE INDEX idx_config_map_deleted ON config_map (cluster_uuid, deleted);
COMMENT ON INDEX idx_config_map_deleted IS 'Filter for purging soft-deleted config maps';

CREATE TABLE container (
  uuid bytea16 NOT NULL,
  pod_uuid bytea16 NOT NULL,
  name citext NOT NULL,
  image citext NOT NULL,
  image_pull_policy image_pull_policy,
  cpu_limits bigint,
  cpu_requests bigint,
  memory_limits bigint,
  memory_requests bigint,
  state container_state,
  state_details text,
  ready boolenum NOT NULL,
  started boolenum NOT NULL,
  restart_count int NOT NULL,
  icinga_state icinga_state NOT NULL,
  icinga_state_reason text,

  CONSTRAINT pk_container PRIMARY KEY (uuid)
);

CREATE INDEX idx_container_pod_uuid ON container (pod_uuid);
COMMENT ON INDEX idx_container_pod_uuid IS 'Filter for containers of a pod';

CREATE TABLE init_container (
  uuid bytea16 NOT NULL,
  pod_uuid bytea16 NOT NULL,
  name citext NOT NULL,
  image citext NOT NULL,
  image_pull_policy image_pull_policy,
  cpu_limits bigint,
  cpu_requests bigint,
  memory_limits bigint,
  memory_requests bigint,
  state container_state,
  state_details text,
  icinga_state icinga_state NOT NULL,
  icinga_state_reason text,

  CONSTRAINT pk_init_container PRIMARY KEY (uuid)
);

CREATE INDEX idx_init_container_pod_uuid ON init_container (pod_uuid);
COMMENT ON INDEX idx_init_container_pod_uuid IS 'Filter for init containers of a pod';

CREATE TABLE sidecar_container (
  uuid bytea16 NOT NULL,
  pod_uuid bytea16 NOT NULL,
  name citext NOT NULL,
  image citext NOT NULL,
  image_pull_policy image_pull_policy,
  cpu_limits bigint,
  cpu_requests bigint,
  memory_limits bigint,
  memory_requests bigint,
  state container_state,
  state_details text,
  ready boolenum NOT NULL,
  started boolenum NOT NULL,
  restart_count int NOT NULL,
  icinga_state icinga_state NOT NULL,
  icinga_state_reason text,

  CONSTRAINT pk_sidecar_container PRIMARY KEY (uuid)
);

CREATE INDEX idx_sidecar_container_pod_uuid ON sidecar_container (pod_uuid);
COMMENT ON INDEX idx_sidecar_container_pod_uuid IS 'Filter for sidecar containers of a pod';

CREATE TABLE container_device (
  container_uuid bytea16 NOT NULL,
  pod_uuid bytea16 NOT NULL,
  name citext NOT NULL,
  path citext NOT NULL,

  CONSTRAINT pk_container_device PRIMARY KEY (container_uuid, name)
);

CREATE TABLE container_log (
  container_uuid bytea16 NOT NULL,
  pod_uuid bytea16 NOT NULL,
  logs text NOT NULL,
  last_update bigint NOT NULL,

  CONSTRAINT pk_container_log PRIMARY KEY (container_uuid)
);

CREATE TABLE container_mount (
  container_uuid bytea16 NOT NULL,
  pod_uuid bytea16 NOT NULL,
  volume_name citext NOT NULL,
  path citext NOT NULL,
  sub_path citext,
  read_only boolenum NOT NULL,

  CONSTRAINT pk_container_mount PRIMARY KEY (container_uuid, volume_name)
);

CREATE TABLE cron_job (
  uuid bytea16 NOT NULL,
  cluster_uuid bytea16 NOT NULL,
  namespace citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  resource_version varchar(255) NOT NULL,
  schedule citext NOT NULL,
  timezone citext,
  starting_deadline_seconds bigint,
  concurrency_policy concurrency_policy NOT NULL,
  suspend boolenum NOT NULL,
  successful_jobs_history_limit int NOT NULL,
  failed_jobs_history_limit int NOT NULL,
  active int NOT NULL,
  last_schedule_time bigint,
  last_successful_time bigint,
  icinga_state icinga_state NOT NULL,
  icinga_state_reason text NOT NULL,
  yaml text,
  created bigint NOT NULL,
  deleted bigint,

  CONSTRAINT pk_cron_job PRIMARY KEY (uuid)
);

CREATE INDEX idx_cron_job_deleted ON cron_job (cluster_uuid, deleted);
COMMENT ON INDEX idx_cron_job_deleted IS 'Filter for purging soft-deleted cron jobs';

CREATE TABLE daemon_set (
  uuid bytea16 NOT NULL,
  cluster_uuid bytea16 NOT NULL,
  namespace citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  resource_version varchar(255) NOT NULL,
  update_strategy update_strategy NOT NULL,
  min_ready_seconds int NOT NULL,
  desired_number_scheduled int NOT NULL,
  current_number_scheduled int NOT NULL,
  number_misscheduled int NOT NULL,
  number_ready int NOT NULL,
  update_number_scheduled int NOT NULL,
  number_available int NOT NULL,
  number_unavailable int NOT NULL,
  yaml text,
  icinga_state icinga_state NOT NULL,
  icinga_state_reason text NOT NULL,
  created bigint NOT NULL,
  deleted bigint,

  CONSTRAINT pk_daemon_set PRIMARY KEY (uuid)
);

CREATE INDEX idx_daemon_set_deleted ON daemon_set (cluster_uuid, deleted);
COMMENT ON INDEX idx_daemon_set_deleted IS 'Filter for purging soft-deleted daemon sets';

CREATE TABLE daemon_set_condition (
  daemon_set_uuid bytea16 NOT NULL,
  type citext NOT NULL,
  status resource_condition_status NOT NULL,
  last_transition bigint NOT NULL,
  reason citext NOT NULL,
  message text,

  CONSTRAINT pk_daemon_set_condition PRIMARY KEY (daemon_set_uuid, type)
);

CREATE TABLE daemon_set_owner (
  daemon_set_uuid bytea16 NOT NULL,
  owner_uuid bytea16 NOT NULL,
  kind citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  controller boolenum NOT NULL,
  block_owner_deletion boolenum NOT NULL,

  CONSTRAINT pk_daemon_set_owner PRIMARY KEY (daemon_set_uuid, owner_uuid)
);

CREATE TYPE deployment_strategy AS ENUM ('Recreate', 'RollingUpdate');

CREATE TABLE deployment (
  uuid bytea16 NOT NULL,
  cluster_uuid bytea16 NOT NULL,
  namespace citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  resource_version varchar(255) NOT NULL,
  strategy deployment_strategy NOT NULL,
  min_ready_seconds int NOT NULL,
  progress_deadline_seconds int NOT NULL,
  paused boolenum NOT NULL,
  desired_replicas int NOT NULL,
  actual_replicas int NOT NULL,
  updated_replicas int NOT NULL,
  ready_replicas int NOT NULL,
  available_replicas int NOT NULL,
  unavailable_replicas int NOT NULL,
  yaml text,
  icinga_state icinga_state NOT NULL,
  icinga_state_reason text NOT NULL,
  created bigint NOT NULL,
  deleted bigint,

  CONSTRAINT pk_deployment PRIMARY KEY (uuid)
);

CREATE INDEX idx_deployment_deleted ON deployment (cluster_uuid, deleted);
COMMENT ON INDEX idx_deployment_deleted IS 'Filter for purging soft-deleted deployments';

CREATE TABLE deployment_condition (
  deployment_uuid bytea16 NOT NULL,
  type citext NOT NULL,
  status resource_condition_status NOT NULL,
  last_update bigint NOT NULL,
  last_transition bigint NOT NULL,
  reason citext NOT NULL,
  message text,

  CONSTRAINT pk_deployment_condition PRIMARY KEY (deployment_uuid, type)
);

CREATE TABLE deployment_owner (
  deployment_uuid bytea16 NOT NULL,
  owner_uuid bytea16 NOT NULL,
  kind citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  controller boolenum NOT NULL,
  block_owner_deletion boolenum NOT NULL,

  CONSTRAINT pk_deployment_owner PRIMARY KEY (deployment_uuid, owner_uuid)
);

CREATE TABLE endpoint (
  uuid bytea16 NOT NULL,
  endpoint_slice_uuid bytea16 NOT NULL,
  host_name citext NOT NULL,
  node_name citext NOT NULL,
  ready boolenum,
  serving boolenum,
  terminating boolenum,
  address citext NOT NULL,
  protocol protocol NOT NULL,
  port int NOT NULL,
  port_name citext NOT NULL,
  app_protocol citext NOT NULL,

  CONSTRAINT pk_endpoint PRIMARY KEY (uuid)
);

CREATE TABLE endpoint_slice (
  uuid bytea16 NOT NULL,
  cluster_uuid bytea16 NOT NULL,
  namespace citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  resource_version varchar(255) NOT NULL,
  address_type address_type NOT NULL,
  created bigint NOT NULL,
  deleted bigint,

  CONSTRAINT pk_endpoint_slice PRIMARY KEY (uuid)
);

CREATE INDEX idx_endpoint_slice_deleted ON endpoint_slice (cluster_uuid, deleted);
COMMENT ON INDEX idx_endpoint_slice_deleted IS 'Filter for purging soft-deleted endpoint slices';

CREATE TYPE endpoint_target_ref_kind AS ENUM ('pod', 'node');

CREATE TABLE endpoint_target_ref (
  endpoint_slice_uuid bytea16 NOT NULL,
  kind endpoint_target_ref_kind,
  namespace citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  api_version citext NOT NULL,
  resource_version citext NOT NULL,

  CONSTRAINT pk_endpoint_target_ref PRIMARY KEY (endpoint_slice_uuid)
);

CREATE TABLE event (
  uuid bytea16 NOT NULL,
  cluster_uuid bytea16 NOT NULL,
  reference_uuid bytea16 NOT NULL,
  namespace varchar(255) NOT NULL,
  name varchar(270) NOT NULL,
  uid varchar(255) NOT NULL,
  resource_version varchar(255) NOT NULL,
  reporting_controller varchar(253),
  reporting_instance varchar(128),
  action varchar(128),
  reason varchar(128) NOT NULL,
  note text NOT NULL,
  type varchar(255) NOT NULL,
  reference_kind citext NOT NULL,
  reference_namespace varchar(255),
  reference_name varchar(253) NOT NULL,
  first_seen bigint NOT NULL,
  last_seen bigint NOT NULL,
  count int NOT NULL,
  yaml text,
  created bigint NOT NULL,

  CONSTRAINT pk_event PRIMARY KEY (uuid)
);

CREATE INDEX idx_event_created ON event (created);
COMMENT ON INDEX idx_event_created IS 'Filter for deleting old events';

CREATE TABLE ingress (
  uuid bytea16 NOT NULL,
  cluster_uuid bytea16 NOT NULL,
  namespace citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  resource_version varchar(255) NOT NULL,
  yaml text,
  created bigint NOT NULL,
  deleted bigint,

  CONSTRAINT pk_ingress PRIMARY KEY (uuid)
);

CREATE INDEX idx_ingress_deleted ON ingress (cluster_uuid, deleted);
COMMENT ON INDEX idx_ingress_deleted IS 'Filter for purging soft-deleted ingresses';

CREATE TABLE ingress_backend_resource (
  resource_uuid bytea16 NOT NULL,
  ingress_uuid bytea16 NOT NULL,
  ingress_rule_uuid bytea16,
  api_group citext,
  kind citext NOT NULL,
  name citext NOT NULL,

  CONSTRAINT pk_ingress_backend_resource PRIMARY KEY (resource_uuid, ingress_uuid)
);

CREATE TABLE ingress_backend_service (
  service_uuid bytea16 NOT NULL,
  ingress_uuid bytea16 NOT NULL,
  ingress_rule_uuid bytea16,
  service_name citext NOT NULL,
  service_port_name citext,
  service_port_number int,

  CONSTRAINT pk_ingress_backend_service PRIMARY KEY (service_uuid, ingress_uuid)
);

CREATE TYPE ingress_rule_path_type AS ENUM ('Exact', 'Prefix', 'ImplementationSpecific');

CREATE TABLE ingress_rule (
  uuid bytea16 NOT NULL,
  backend_uuid bytea16 NOT NULL,
  ingress_uuid bytea16 NOT NULL,
  host citext,
  path citext,
  path_type ingress_rule_path_type NOT NULL,

  CONSTRAINT pk_ingress_rule PRIMARY KEY (uuid)
);

CREATE TABLE ingress_tls (
  ingress_uuid bytea16 NOT NULL,
  tls_host citext NOT NULL,
  tls_secret citext,

  CONSTRAINT pk_ingress_tls PRIMARY KEY (ingress_uuid)
);

CREATE TYPE job_completion_mode AS ENUM ('NonIndexed', 'Indexed');

CREATE TABLE job (
  uuid bytea16 NOT NULL,
  cluster_uuid bytea16 NOT NULL,
  namespace citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  resource_version varchar(255) NOT NULL,
  parallelism int,
  completions int,
  active_deadline_seconds bigint,
  backoff_limit int,
  ttl_seconds_after_finished int,
  completion_mode job_completion_mode,
  suspend boolenum NOT NULL,
  start_time bigint,
  completion_time bigint,
  active int NOT NULL,
  succeeded int NOT NULL,
  failed int NOT NULL,
  yaml text,
  icinga_state icinga_state NOT NULL,
  icinga_state_reason text NOT NULL,
  created bigint NOT NULL,
  deleted bigint,

  CONSTRAINT pk_job PRIMARY KEY (uuid)
);

CREATE INDEX idx_job_deleted ON job (cluster_uuid, deleted);
COMMENT ON INDEX idx_job_deleted IS 'Filter for purging soft-deleted jobs';

CREATE TABLE job_condition (
  job_uuid bytea16 NOT NULL,
  type citext NOT NULL,
  status resource_condition_status NOT NULL,
  last_probe bigint,
  last_transition bigint NOT NULL,
  reason citext NOT NULL,
  message text,

  CONSTRAINT pk_job_condition PRIMARY KEY (job_uuid, type)
);

CREATE TABLE job_owner (
  job_uuid bytea16 NOT NULL,
  owner_uuid bytea16 NOT NULL,
  kind citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  controller boolenum NOT NULL,
  block_owner_deletion boolenum NOT NULL,

  CONSTRAINT pk_job_owner PRIMARY KEY (job_uuid, owner_uuid)
);

CREATE TYPE namespace_phase AS ENUM ('Active', 'Terminating');

CREATE TABLE namespace (
  uuid bytea16 NOT NULL,
  cluster_uuid bytea16 NOT NULL,
  namespace citext NOT NULL, /* TODO: Remove. A namespace does not have a namespace. */
  name citext NOT NULL,
  uid citext NOT NULL,
  resource_version varchar(255) NOT NULL,
  phase namespace_phase NOT NULL,
  yaml text,
  created bigint NOT NULL,
  deleted bigint,

  CONSTRAINT pk_namespace PRIMARY KEY (uuid)
);

CREATE INDEX idx_namespace_deleted ON namespace (cluster_uuid, deleted);
COMMENT ON INDEX idx_namespace_deleted IS 'Filter for purging soft-deleted namespaces';

CREATE TABLE namespace_condition (
  namespace_uuid bytea16 NOT NULL,
  type citext NOT NULL,
  status resource_condition_status NOT NULL,
  last_transition bigint NOT NULL,
  reason citext NOT NULL,
  message text,

  CONSTRAINT pk_namespace_condition PRIMARY KEY (namespace_uuid, type)
);

CREATE TABLE node (
  uuid bytea16 NOT NULL,
  cluster_uuid bytea16 NOT NULL,
  namespace citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  resource_version varchar(255) NOT NULL,
  pod_cidr varchar(255) NOT NULL,
  num_ips int NOT NULL,
  unschedulable boolenum NOT NULL,
  ready boolenum NOT NULL,
  cpu_capacity bigint NOT NULL,
  cpu_allocatable bigint NOT NULL,
  memory_capacity bigint NOT NULL,
  memory_allocatable bigint NOT NULL,
  pod_capacity int NOT NULL,
  yaml text,
  roles varchar(255) NOT NULL,
  machine_id varchar(255) NOT NULL,
  system_uuid varchar(255) NOT NULL,
  boot_id varchar(255) NOT NULL,
  kernel_version varchar(255) NOT NULL,
  os_image varchar(512) NOT NULL,
  operating_system varchar(255) NOT NULL,
  architecture varchar(255) NOT NULL,
  container_runtime_version varchar(255) NOT NULL,
  kubelet_version varchar(255) NOT NULL,
  kube_proxy_version varchar(255) NOT NULL,
  icinga_state icinga_state NOT NULL,
  icinga_state_reason text NOT NULL,
  created bigint NOT NULL,
  deleted bigint,

  CONSTRAINT pk_node PRIMARY KEY (uuid)
);

CREATE INDEX idx_node_deleted ON node (cluster_uuid, deleted);
COMMENT ON INDEX idx_node_deleted IS 'Filter for purging soft-deleted nodes';

CREATE TABLE node_condition (
  node_uuid bytea16 NOT NULL,
  type citext NOT NULL,
  status resource_condition_status NOT NULL,
  last_heartbeat bigint NOT NULL,
  last_transition bigint NOT NULL,
  reason citext NOT NULL,
  message text,

  CONSTRAINT pk_node_condition PRIMARY KEY (node_uuid, type)
);

CREATE TABLE node_volume (
  node_uuid bytea16 NOT NULL,
  name citext NOT NULL,
  device_path citext NOT NULL,
  mounted boolenum NOT NULL,

  CONSTRAINT pk_node_volume PRIMARY KEY (node_uuid, name)
);

CREATE TYPE persistent_volume_phase AS ENUM ('Pending', 'Available', 'Bound', 'Released', 'Failed');
CREATE TYPE persistent_volume_mode AS ENUM ('Filesystem', 'Block');
CREATE TYPE persistent_volume_reclaim_policy AS ENUM ('Recycle', 'Delete', 'Retain');

CREATE TABLE persistent_volume (
  uuid bytea16 NOT NULL,
  cluster_uuid bytea16 NOT NULL,
  namespace citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  resource_version varchar(255) NOT NULL,
  capacity bigint NOT NULL,
  phase persistent_volume_phase NOT NULL,
  reason citext,
  message text,
  access_modes smallint,
  volume_mode persistent_volume_mode NOT NULL,
  volume_source_type citext NOT NULL,
  storage_class citext,
  volume_source text NOT NULL,
  reclaim_policy persistent_volume_reclaim_policy NOT NULL,
  yaml text,
  created bigint NOT NULL,
  deleted bigint,

  CONSTRAINT pk_persistent_volume PRIMARY KEY (uuid)
);

CREATE INDEX idx_persistent_volume_deleted ON persistent_volume (cluster_uuid, deleted);
COMMENT ON INDEX idx_persistent_volume_deleted IS 'Filter for purging soft-deleted persistent volumes';

CREATE TABLE persistent_volume_claim_ref (
  persistent_volume_uuid bytea16 NOT NULL,
  kind citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,

  CONSTRAINT pk_persistent_volume_claim_ref PRIMARY KEY (persistent_volume_uuid, uid)
);

CREATE TYPE pod_restart_policy AS ENUM ('Always', 'OnFailure', 'Never');
CREATE TYPE pod_phase AS ENUM ('Pending', 'Running', 'Succeeded', 'Failed');
CREATE TYPE pod_qos AS ENUM ('Guaranteed', 'Burstable', 'BestEffort');

CREATE TABLE pod (
  uuid bytea16 NOT NULL,
  cluster_uuid bytea16 NOT NULL,
  namespace citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  resource_version varchar(255) NOT NULL,
  node_name varchar(253),
  nominated_node_name varchar(253),
  ip varchar(255),
  restart_policy pod_restart_policy NOT NULL,
  cpu_limits bigint,
  cpu_requests bigint,
  memory_limits bigint,
  memory_requests bigint,
  phase pod_phase NOT NULL,
  icinga_state icinga_state NOT NULL,
  icinga_state_reason text,
  reason varchar(255),
  message text,
  qos pod_qos,
  yaml text,
  created bigint NOT NULL,
  deleted bigint,

  CONSTRAINT pk_pod PRIMARY KEY (uuid)
);

CREATE INDEX idx_pod_deleted ON pod (cluster_uuid, deleted);
COMMENT ON INDEX idx_pod_deleted IS 'Filter for purging soft-deleted pods';

CREATE TABLE pod_condition (
  pod_uuid bytea16 NOT NULL,
  type citext NOT NULL,
  status resource_condition_status NOT NULL,
  last_probe bigint,
  last_transition bigint NOT NULL,
  reason citext NOT NULL,
  message text,

  CONSTRAINT pk_pod_condition PRIMARY KEY (pod_uuid, type)
);

CREATE TABLE pod_metrics (
  namespace varchar(255) NOT NULL,
  pod_name varchar(253) NOT NULL,
  container_name varchar(255) NOT NULL,
  timestamp bigint NOT NULL,
  duration bigint NOT NULL,
  cpu_usage real NOT NULL,
  memory_usage real NOT NULL,
  storage_usage real NOT NULL,
  ephemeral_storage_usage real NOT NULL,

  CONSTRAINT pk_pod_metrics PRIMARY KEY (namespace, pod_name)
);

CREATE TABLE pod_owner (
  pod_uuid bytea16 NOT NULL,
  owner_uuid bytea16 NOT NULL,
  kind citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  controller boolenum NOT NULL,
  block_owner_deletion boolenum NOT NULL,

  CONSTRAINT pk_pod_owner PRIMARY KEY (pod_uuid, owner_uuid)
);

CREATE TABLE pod_pvc (
  pod_uuid bytea16 NOT NULL,
  volume_name citext NOT NULL,
  claim_name citext NOT NULL,
  read_only boolenum NOT NULL,

  CONSTRAINT pk_pod_pvc PRIMARY KEY (pod_uuid, volume_name, claim_name)
);

CREATE TABLE pod_volume (
  pod_uuid bytea16 NOT NULL,
  volume_name citext NOT NULL,
  type citext NOT NULL,
  source text NOT NULL,

  CONSTRAINT pk_pod_volume PRIMARY KEY (pod_uuid, volume_name)
);

CREATE TABLE prometheus_cluster_metric (
  cluster_uuid bytea16 NOT NULL,
  timestamp bigint NOT NULL,
  category varchar(255) NOT NULL,
  name varchar(255) NOT NULL,
  value double precision NOT NULL,

  CONSTRAINT pk_prometheus_cluster_metric PRIMARY KEY (cluster_uuid, timestamp, category, name)
);

CREATE INDEX idx_prometheus_cluster_metric_timestamp ON prometheus_cluster_metric (timestamp);
COMMENT ON INDEX idx_prometheus_cluster_metric_timestamp IS 'Filter for deleting old cluster metrics';

CREATE TABLE prometheus_container_metric (
  container_uuid bytea16 NOT NULL,
  timestamp bigint NOT NULL,
  category varchar(255) NOT NULL,
  name varchar(255) NOT NULL,
  value double precision NOT NULL,

  CONSTRAINT pk_prometheus_container_metric PRIMARY KEY (container_uuid, timestamp, category, name)
);

CREATE INDEX idx_prometheus_container_metric_timestamp ON prometheus_container_metric (timestamp);
COMMENT ON INDEX idx_prometheus_container_metric_timestamp IS 'Filter for deleting old container metrics';

CREATE TABLE prometheus_node_metric (
  node_uuid bytea16 NOT NULL,
  timestamp bigint NOT NULL,
  category varchar(255) NOT NULL,
  name varchar(255) NOT NULL,
  value double precision NOT NULL,

  CONSTRAINT pk_prometheus_node_metric PRIMARY KEY (node_uuid, timestamp, category, name)
);

CREATE INDEX idx_prometheus_node_metric_timestamp ON prometheus_node_metric (timestamp);
COMMENT ON INDEX idx_prometheus_node_metric_timestamp IS 'Filter for deleting old node metrics';

CREATE TABLE prometheus_pod_metric (
  pod_uuid bytea16 NOT NULL,
  timestamp bigint NOT NULL,
  category varchar(255) NOT NULL,
  name varchar(255) NOT NULL,
  value double precision NOT NULL,

  CONSTRAINT pk_prometheus_pod_metric PRIMARY KEY (pod_uuid, timestamp, category, name)
);

CREATE INDEX idx_prometheus_pod_metric_timestamp ON prometheus_pod_metric (timestamp);
COMMENT ON INDEX idx_prometheus_pod_metric_timestamp IS 'Filter for deleting old pod metrics';

CREATE TYPE pvc_phase AS ENUM ('Pending', 'Bound', 'Lost');
CREATE TYPE pvc_volume_mode AS ENUM ('Block', 'Filesystem');

CREATE TABLE pvc (
  uuid bytea16 NOT NULL,
  cluster_uuid bytea16 NOT NULL,
  namespace citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  resource_version varchar(255) NOT NULL,
  desired_access_modes smallint NOT NULL,
  actual_access_modes smallint,
  minimum_capacity bigint,
  actual_capacity bigint,
  phase pvc_phase NOT NULL,
  volume_name citext,
  volume_mode pvc_volume_mode,
  storage_class citext,
  yaml text,
  created bigint NOT NULL,
  deleted bigint,

  CONSTRAINT pk_pvc PRIMARY KEY (uuid)
);

CREATE INDEX idx_pvc_deleted ON pvc (cluster_uuid, deleted);
COMMENT ON INDEX idx_pvc_deleted IS 'Filter for purging soft-deleted PVCs';

CREATE TABLE pvc_condition (
  pvc_uuid bytea16 NOT NULL,
  type citext NOT NULL,
  status resource_condition_status NOT NULL,
  last_probe bigint,
  last_transition bigint NOT NULL,
  reason citext NOT NULL,
  message text,

  CONSTRAINT pk_pvc_condition PRIMARY KEY (pvc_uuid, type)
);

CREATE TABLE replica_set (
  uuid bytea16 NOT NULL,
  cluster_uuid bytea16 NOT NULL,
  namespace citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  resource_version varchar(255) NOT NULL,
  desired_replicas int NOT NULL,
  min_ready_seconds int NOT NULL,
  actual_replicas int NOT NULL,
  fully_labeled_replicas int NOT NULL,
  ready_replicas int NOT NULL,
  available_replicas int NOT NULL,
  yaml text,
  icinga_state icinga_state NOT NULL,
  icinga_state_reason text NOT NULL,
  created bigint NOT NULL,
  deleted bigint,

  CONSTRAINT pk_replica_set PRIMARY KEY (uuid)
);

CREATE INDEX idx_replica_set_deleted ON replica_set (cluster_uuid, deleted);
COMMENT ON INDEX idx_replica_set_deleted IS 'Filter for purging soft-deleted replica sets';

CREATE TABLE replica_set_condition (
  replica_set_uuid bytea16 NOT NULL,
  type citext NOT NULL,
  status resource_condition_status NOT NULL,
  last_transition bigint NOT NULL,
  reason citext NOT NULL,
  message text,

  CONSTRAINT pk_replica_set_condition PRIMARY KEY (replica_set_uuid, type)
);

CREATE TABLE replica_set_owner (
  replica_set_uuid bytea16 NOT NULL,
  owner_uuid bytea16 NOT NULL,
  kind citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  controller boolenum NOT NULL,
  block_owner_deletion boolenum NOT NULL,

  CONSTRAINT pk_replica_set_owner PRIMARY KEY (replica_set_uuid, owner_uuid)
);

CREATE TABLE secret (
  uuid bytea16 NOT NULL,
  cluster_uuid bytea16 NOT NULL,
  namespace citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  resource_version varchar(255) NOT NULL,
  type citext NOT NULL,
  immutable boolenum NOT NULL,
  created bigint NOT NULL,
  deleted bigint,

  CONSTRAINT pk_secret PRIMARY KEY (uuid)
);

CREATE INDEX idx_secret_deleted ON secret (cluster_uuid, deleted);
COMMENT ON INDEX idx_secret_deleted IS 'Filter for purging soft-deleted secrets';

CREATE TYPE service_type AS ENUM ('ClusterIP', 'NodePort', 'LoadBalancer', 'ExternalName');
CREATE TYPE service_session_affinity AS ENUM ('None', 'ClientIP');
CREATE TYPE service_traffic_policy AS ENUM ('Cluster', 'Local');
CREATE TYPE ip_families AS ENUM ('IPv4', 'IPv6', 'DualStack', 'Unknown');
CREATE TYPE ip_family_policy AS ENUM ('SingleStack', 'PreferDualStack', 'RequireDualStack');

CREATE TABLE service (
  uuid bytea16 NOT NULL,
  cluster_uuid bytea16 NOT NULL,
  namespace citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  resource_version varchar(255) NOT NULL,
  cluster_ip citext NOT NULL,
  cluster_ips citext NOT NULL,
  type service_type NOT NULL,
  external_ips citext,
  session_affinity service_session_affinity NOT NULL,
  external_name citext,
  external_traffic_policy service_traffic_policy,
  health_check_node_port int,
  publish_not_ready_addresses boolenum NOT NULL,
  ip_families ip_families,
  ip_family_policy ip_family_policy,
  allocate_load_balancer_node_ports boolenum NOT NULL,
  load_balancer_class citext,
  internal_traffic_policy service_traffic_policy NOT NULL,
  yaml text,
  created bigint NOT NULL,
  deleted bigint,

  CONSTRAINT pk_service PRIMARY KEY (uuid)
);

CREATE INDEX idx_service_deleted ON service (cluster_uuid, deleted);
COMMENT ON INDEX idx_service_deleted IS 'Filter for purging soft-deleted services';

CREATE TABLE service_condition (
  service_uuid bytea16 NOT NULL,
  type citext NOT NULL,
  status resource_condition_status NOT NULL,
  observed_generation bigint,
  last_transition bigint,
  reason citext NOT NULL,
  message text,

  CONSTRAINT pk_service_condition PRIMARY KEY (service_uuid, type)
);

CREATE TABLE service_pod (
  service_uuid bytea16 NOT NULL,
  pod_uuid bytea16 NOT NULL,

  CONSTRAINT pk_service_pod PRIMARY KEY (service_uuid, pod_uuid)
);

CREATE INDEX idx_service_pod_pod_uuid ON service_pod (pod_uuid);
COMMENT ON INDEX idx_service_pod_pod_uuid IS 'Filter for links of a pod';

CREATE TABLE service_port (
  service_uuid bytea16 NOT NULL,
  name citext NOT NULL,
  protocol protocol NOT NULL,
  app_protocol citext NOT NULL,
  port int NOT NULL,
  target_port citext NOT NULL,
  node_port int NOT NULL,

  CONSTRAINT pk_service_port PRIMARY KEY (service_uuid, name)
);

CREATE TABLE service_selector (
  uuid bytea16 NOT NULL,
  service_uuid bytea16 NOT NULL,
  name citext NOT NULL,
  value citext NOT NULL,

  CONSTRAINT pk_service_selector PRIMARY KEY (uuid)
);

CREATE INDEX idx_service_selector_service_uuid ON service_selector (service_uuid);
COMMENT ON INDEX idx_service_selector_service_uuid IS 'Filter for selectors of a service';

CREATE TYPE pod_management_policy AS ENUM ('OrderedReady', 'Parallel');
CREATE TYPE pvc_retention_policy AS ENUM ('Retain', 'Delete');

CREATE TABLE stateful_set (
  uuid bytea16 NOT NULL,
  cluster_uuid bytea16 NOT NULL,
  namespace citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  resource_version varchar(255) NOT NULL,
  desired_replicas int NOT NULL,
  service_name citext NOT NULL,
  pod_management_policy pod_management_policy NOT NULL,
  update_strategy update_strategy NOT NULL,
  min_ready_seconds int NOT NULL,
  persistent_volume_claim_retention_policy_when_deleted pvc_retention_policy NOT NULL,
  persistent_volume_claim_retention_policy_when_scaled pvc_retention_policy NOT NULL,
  ordinals int NOT NULL,
  actual_replicas int NOT NULL,
  ready_replicas int NOT NULL,
  current_replicas int NOT NULL,
  updated_replicas int NOT NULL,
  available_replicas int NOT NULL,
  yaml text,
  icinga_state icinga_state NOT NULL,
  icinga_state_reason text NOT NULL,
  created bigint NOT NULL,
  deleted bigint,

  CONSTRAINT pk_stateful_set PRIMARY KEY (uuid)
);

CREATE INDEX idx_stateful_set_deleted ON stateful_set (cluster_uuid, deleted);
COMMENT ON INDEX idx_stateful_set_deleted IS 'Filter for purging soft-deleted stateful sets';

CREATE TABLE stateful_set_condition (
  stateful_set_uuid bytea16 NOT NULL,
  type citext NOT NULL,
  status resource_condition_status NOT NULL,
  last_transition bigint NOT NULL,
  reason citext NOT NULL,
  message text,

  CONSTRAINT pk_stateful_set_condition PRIMARY KEY (stateful_set_uuid, type)
);

CREATE TABLE stateful_set_owner (
  stateful_set_uuid bytea16 NOT NULL,
  owner_uuid bytea16 NOT NULL,
  kind citext NOT NULL,
  name citext NOT NULL,
  uid citext NOT NULL,
  controller boolenum NOT NULL,
  block_owner_deletion boolenum NOT NULL,

  CONSTRAINT pk_stateful_set_owner PRIMARY KEY (stateful_set_uuid, owner_uuid)
);

CREATE TABLE favorite (
  resource_uuid bytea16 NOT NULL,
  kind citext NOT NULL,
  username citext NOT NULL,
  priority int,

  CONSTRAINT pk_favorite PRIMARY KEY (resource_uuid, username)
);

CREATE INDEX idx_favorite_username ON favorite (username, kind);
COMMENT ON INDEX idx_favorite_username IS 'Favorites filtered by username and kind';

CREATE TABLE kubernetes_instance (
  uuid bytea16 NOT NULL,
  cluster_uuid bytea16 NOT NULL,
  version varchar(255) NOT NULL,
  kubernetes_version varchar(255) NOT NULL,
  kubernetes_heartbeat bigint,
  kubernetes_api_reachable boolenum NOT NULL,
  message text,
  heartbeat bigint NOT NULL,

  CONSTRAINT pk_kubernetes_instance PRIMARY KEY (uuid)
);

CREATE TYPE config_key AS ENUM (
  'notifications.url',
  'notifications.username',
  'notifications.password',
  'notifications.icingaweb2_url',
  'prometheus.url',
  'prometheus.insecure',
  'prometheus.username',
  'prometheus.password',
  'prometheus.token',
  'prometheus.token_file'
);

CREATE TABLE config (
  cluster_uuid bytea16 NOT NULL,
  "key" config_key NOT NULL,
  value text NOT NULL,
  locked boolenum NOT NULL,

  CONSTRAINT pk_config PRIMARY KEY ("key", cluster_uuid)
);

CREATE TABLE kubernetes_schema (
  id serial,
  version varchar(255) NOT NULL,
  timestamp bigint NOT NULL,
  success boolenum,
  reason text,

  CONSTRAINT pk_kubernetes_schema PRIMARY KEY (id),
  CONSTRAINT idx_kubernetes_schema_version UNIQUE (version)
);

INSERT INTO kubernetes_schema (version, timestamp, success, reason)
  VALUES ('v0.5.0', EXTRACT(EPOCH from NOW()) * 1000, 'y', 'Initial import');
