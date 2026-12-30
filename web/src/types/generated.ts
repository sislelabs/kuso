// Code generated from the server's Go types by server-go/internal/wiretypes. DO NOT EDIT.
// The field docs are on those types. Rewrite with `make update-goldens`.

export interface KusoProjectSpec {
  description?: string;
  baseDomain?: string;
  defaultRepo?: KusoRepoRef;
  github?: KusoProjectGithubSpec;
  previews?: KusoPreviewsSpec;
  dependencyUpdates?: KusoDependencyUpdates;
  namespace?: string;
  placement?: KusoPlacement;
  alwaysOn?: boolean;
  configAsCode?: KusoConfigAsCode;
  incidentMonitoring?: boolean;
  networkPolicy?: KusoProjectNetworkPolicy;
  quota?: KusoProjectQuota;
  requestLimits?: KusoRequestLimits;
  uptime?: KusoProjectUptime;
  environments?: KusoProjectEnvironment[];
}

export interface KusoServiceSpec {
  project: string;
  displayName?: string;
  internal?: boolean;
  privateEgress?: boolean;
  platformApiEgress?: boolean;
  stopped?: boolean;
  repo?: KusoRepoRef;
  runtime?: string;
  dockerfile?: string;
  watchPaths?: string[];
  command?: string[];
  fromService?: string;
  port?: number;
  domains?: KusoDomain[];
  envVars?: KusoEnvVar[];
  sharedEnvKeys: string[] | null;
  subscribedAddons: string[] | null;
  scale?: KusoScaleSpec;
  requestLimits?: KusoRequestLimits;
  sleep?: KusoServiceSleep;
  healthcheck?: KusoHealthcheck;
  stopGraceSeconds?: number;
  tcpLiveness?: boolean;
  resources?: Record<string, unknown>;
  securityContext?: KusoSecurityContext;
  static?: KusoStaticSpec;
  buildpacks?: KusoBuildpacksSpec;
  buildArgs?: Record<string, string>;
  publicEnv?: string[];
  image?: KusoImage;
  placement?: KusoPlacement;
  files?: KusoFile[];
  volumes?: KusoVolume[];
  github?: KusoServiceGithubSpec;
  previews?: KusoServicePreviews;
  dependencyUpdates?: KusoDependencyUpdates;
  release?: KusoReleaseSpec;
  snapshotBeforeDeploy?: boolean;
  waitForCI?: boolean;
  strictBuildSecrets?: boolean;
  autoDeployPaused?: boolean;
  uptime?: KusoServiceUptime;
  verify?: KusoServiceVerify;
}

export interface KusoEnvironmentSpec {
  project: string;
  service: string;
  kind?: string;
  envScope?: string;
  disableServiceLinks?: boolean;
  ephemeralStorageLimit?: string;
  waitScript?: number;
  basicAuthSecret?: string;
  basicAuthMarker?: string;
  ipAllowList?: KusoIPAllowList;
  maintenance?: KusoMaintenance;
  branch?: string;
  pullRequest?: KusoPullRequest;
  ttl?: KusoTTL;
  image?: KusoImage;
  pendingImage?: KusoImage;
  port?: number;
  healthcheck?: KusoHealthcheck;
  stopGraceSeconds?: number;
  tcpLiveness?: boolean;
  replicaCount?: number;
  autoscaling?: KusoAutoscaling;
  requestLimits?: KusoRequestLimits;
  spreadPolicy?: string;
  sleep?: KusoEnvSleep;
  autoSleep?: boolean;
  activatorBypass?: boolean;
  host?: string;
  additionalHosts?: string[];
  tlsHosts?: string[];
  wildcardDomains?: KusoWildcardDomain[];
  domainRoutes?: KusoDomainRoute[];
  internal?: boolean;
  privateEgress?: boolean;
  platformApiEgress?: boolean;
  stopped?: boolean;
  tlsEnabled?: boolean;
  clusterIssuer?: string;
  ingressClassName?: string;
  envVars?: KusoEnvVar[];
  envOverrides?: string[];
  envFromSecrets?: string[];
  publicEnv?: string[];
  sharedEnvKeys: string[] | null;
  subscribedAddons: string[] | null;
  secretsRev?: string;
  serviceConfig?: string;
  resources?: Record<string, unknown>;
  securityContext?: KusoSecurityContext;
  placement?: KusoPlacement;
  files?: KusoEnvFile[];
  volumes?: KusoVolume[];
  runtime?: string;
  command?: string[];
  release?: KusoReleaseSpec;
  snapshotBeforeDeploy?: boolean;
  minReadySeconds?: number;
  revisionHistoryLimit?: number;
  overrides?: KusoEnvOverrides;
  workloadLabels?: KusoWorkloadLabels;
}

export interface KusoAddonSpec {
  project: string;
  kind: string;
  version?: string;
  size?: string;
  ha?: boolean;
  singleNode?: boolean;
  storageSize?: string;
  resources?: Record<string, unknown>;
  passwordSecret?: KusoSecretKeyRef;
  database?: string;
  backup?: KusoBackup;
  placement?: KusoPlacement;
  external?: KusoAddonExternal;
  podHardening?: boolean;
  envScope?: string;
  appRole?: boolean;
  useInstanceAddon?: string;
  pooler?: KusoAddonPooler;
  publicTCP?: KusoAddonPublicTCP;
  webUI?: KusoAddonWebUI;
  tls?: string;
  syncReplication?: string;
  imagePin?: KusoAddonImagePin;
  variant?: string;
  stopped?: boolean;
  projectNetworkPolicy?: boolean;
  restoreFrom?: KusoAddonRestoreFrom;
}

export interface KusoCronSpec {
  project: string;
  kind?: string;
  service?: string;
  url?: string;
  schedule: string;
  command?: string[];
  suspend?: boolean;
  concurrencyPolicy?: string;
  successfulJobsHistoryLimit?: number;
  failedJobsHistoryLimit?: number;
  activeDeadlineSeconds?: number;
  startingDeadlineSeconds?: number;
  resources?: Record<string, unknown>;
  pinImage?: boolean;
  image?: KusoImage;
  envFromSecrets?: string[];
  placement?: KusoPlacement;
  env?: KusoRunEnv[];
  envScope?: string;
  displayName?: string;
  onFailure?: KusoCronOnFailure;
  privateEgress?: boolean;
  platformApiEgress?: boolean;
  securityContext?: KusoSecurityContext;
}

export interface ServiceEnvVar {
  name: string;
  value?: string;
  valueFrom?: Record<string, unknown>;
  source?: string;
  addon?: string;
  envValue?: string;
  envRef?: string;
  envOnly?: boolean;
  noServiceValue?: boolean;
  plain?: boolean;
}

export interface CreateProjectRequest {
  name: string;
  description?: string;
  baseDomain?: string;
  namespace?: string;
  defaultRepo?: RepoRef;
  github?: GitHubInstallationRef;
  previews?: PreviewsSettings;
}

export interface UpdateProjectRequest {
  description?: string;
  baseDomain?: string;
  defaultRepo?: RepoRef;
  github?: GitHubInstallationRef;
  previews?: PreviewsPatch;
  dependencyUpdates?: DependencyUpdatesPatch;
  alwaysOn?: boolean;
  incidentMonitoring?: boolean;
  uptime?: UptimePatch;
  requestLimits?: RequestLimitsPatch;
  clearDefaultRepo?: boolean;
  configAsCode?: ConfigAsCodePatch;
}

export interface CreateServiceRequest {
  name: string;
  displayName?: string;
  repo?: ServiceRepoSpec;
  runtime?: string;
  github?: GitHubInstallationRef;
  dockerfile?: string;
  command?: string[];
  fromService?: string;
  port?: number;
  domains?: ServiceDomain[];
  envVars?: EnvVar[];
  scale?: ServiceScale;
  sleep?: ServiceSleep;
  static?: ServiceStatic;
  buildpacks?: ServiceBuildpacks;
  image?: ServiceImage;
  release?: ServiceRelease;
  snapshotBeforeDeploy?: boolean;
  buildArgs?: Record<string, string>;
  publicEnv?: string[];
  securityContext?: ServiceSecurityContext;
  resources?: Record<string, unknown>;
  skipFirstBuild?: boolean;
  envValues?: EnvValue[];
  subscribedAddons?: string[];
}

export interface PatchServiceRequest {
  displayName?: string;
  port?: number;
  runtime?: string;
  domains?: ServiceDomain[];
  internal?: boolean;
  privateEgress?: boolean;
  platformApiEgress?: boolean;
  stopped?: boolean;
  scale?: PatchScaleRequest;
  sleep?: PatchSleepRequest;
  placement?: PatchPlacementRequest;
  volumes?: VolumePatch[];
  resources?: Record<string, unknown>;
  repo?: PatchRepoRequest;
  privateSubmodules?: string[];
  previews?: PatchPreviewsRequest;
  dependencyUpdates?: DependencyUpdatesPatch;
  static?: ServiceStatic;
  buildpacks?: ServiceBuildpacks;
  image?: ServiceImageSpec;
  dockerfile?: string;
  watchPaths?: string[];
  command?: string[];
  release?: PatchReleaseRequest;
  snapshotBeforeDeploy?: boolean;
  waitForCI?: boolean;
  strictBuildSecrets?: boolean;
  autoDeployPaused?: boolean;
  requestLimits?: RequestLimitsPatch;
  uptime?: UptimePatch;
  verify?: UpdateVerifySpec;
  buildArgs?: Record<string, string>;
  publicEnv?: string[];
  securityContext?: KusoSecurityContext;
  files?: KusoFile[];
  healthcheck?: KusoHealthcheck;
  stopGraceSeconds?: number;
  tcpLiveness?: boolean;
}

export interface CreateEnvRequest {
  name: string;
  branch: string;
  host?: string;
  shareAddons?: boolean;
  seedFrom?: string;
  addons?: string[];
  s3ReadWrite?: boolean;
}

export interface CreateAddonRequest {
  name: string;
  kind: string;
  version?: string;
  size?: string;
  ha?: boolean;
  storageSize?: string;
  database?: string;
  variant?: string;
  external?: AddonExternalSpec;
  useInstanceAddon?: string;
  pooler?: AddonPoolerSpec;
  tls?: string;
  syncReplication?: string;
  placement?: Placement;
  externalCredentials?: Record<string, string>;
}

export interface UpdateAddonRequest {
  version?: string;
  size?: string;
  ha?: boolean;
  storageSize?: string;
  database?: string;
  backup?: UpdateAddonBackup;
  pooler?: AddonPoolerPatch;
  tls?: string;
  syncReplication?: string;
}

export interface CreateCronRequest {
  name: string;
  schedule: string;
  command: string[] | null;
  suspend?: boolean;
  pinImage?: boolean;
  concurrencyPolicy?: string;
  activeDeadlineSeconds?: number;
  startingDeadlineSeconds?: number;
}

export interface KusoRepoRef {
  url?: string;
  defaultBranch?: string;
  path?: string;
  provider?: string;
  tokenSecret?: string;
  privateSubmodules?: string[];
}

export interface KusoProjectGithubSpec {
  installationId?: number;
}

export interface KusoPreviewsSpec {
  enabled?: boolean;
  ttlDays?: number;
  baseDomain?: string;
  skipDrafts?: boolean;
  requireLabel?: string;
  basicAuthSecret?: string;
  branchEnvs?: KusoBranchEnvsSpec;
  reclaimAfterDays?: number;
}

export interface KusoDependencyUpdates {
  enabled?: boolean;
  automerge?: string;
}

export interface KusoPlacement {
  labels?: Record<string, string>;
  nodes?: string[];
}

export interface KusoConfigAsCode {
  enabled: boolean;
  allowPrune?: boolean;
}

export interface KusoProjectNetworkPolicy {
  enabled?: boolean;
  platformNamespace?: string;
  extraBlockCIDRs?: string[];
  extraIngressNamespaces?: string[];
  nodeBlockCIDRs?: string[];
  envIsolation?: boolean;
  isolateNonProdEnvs?: boolean;
  knownEnvScopes?: string[];
  addonScopes?: Record<string, string>;
  instanceDBEgress?: boolean;
}

export interface KusoProjectQuota {
  enabled?: boolean;
  cpu?: string;
  memory?: string;
  pods?: string;
  pvcs?: string;
  services?: string;
  defaultPodCPURequest?: string;
  defaultPodMemoryRequest?: string;
  defaultPodCPULimit?: string;
  defaultPodMemoryLimit?: string;
}

export interface KusoRequestLimits {
  maxConcurrent?: number;
  ratePerSecond?: number;
  burst?: number;
}

export interface KusoProjectUptime {
  disabled?: boolean;
}

export interface KusoProjectEnvironment {
  name: string;
  kind?: string;
  branch?: string;
  joinNewServices?: boolean;
  isolation?: KusoEnvironmentIsolation;
  seedFrom?: string;
  ttl?: KusoEnvironmentTTL;
  createdAt?: string;
  layout?: string;
  migration?: Record<string, unknown>;
}

export interface KusoDomain extends KusoDomainRules {
  host?: string;
  tls: boolean;
  tlsSecret?: string;
}

export interface KusoEnvVar {
  name?: string;
  value?: string;
  valueFrom?: Record<string, unknown>;
  source?: string;
  addon?: string;
}

export interface KusoScaleSpec {
  min?: number;
  max?: number;
  targetCPU?: number;
  scaleUpStabilizationSeconds?: number;
  scaleUpPods?: number;
  scaleUpPercent?: number;
  scaleDownStabilizationSeconds?: number;
}

export interface KusoServiceSleep {
  enabled?: boolean;
  afterMinutes?: number;
  wakeOn?: KusoServiceWake;
  nonProduction?: string;
  serveStale?: boolean;
}

export interface KusoHealthcheck {
  path?: string;
  port?: number;
  initialDelaySeconds?: number;
  periodSeconds?: number;
  timeoutSeconds?: number;
  failureThreshold?: number;
  livenessPath?: string;
  livenessFailureThreshold?: number;
}

export interface KusoSecurityContext {
  capabilities?: KusoCapabilities;
  allowPrivilegeEscalation?: boolean;
  hostUsers?: boolean;
}

export interface KusoStaticSpec {
  builderImage?: string;
  runtimeImage?: string;
  buildCmd?: string;
  outputDir?: string;
}

export interface KusoBuildpacksSpec {
  builderImage?: string;
  lifecycleImage?: string;
}

export interface KusoImage {
  repository?: string;
  tag?: string;
  pullPolicy?: string;
  pullSecret?: string;
  digest?: string;
  digestRef?: string;
  archs?: string[];
  archRef?: string;
}

export interface KusoFile {
  path: string;
  content?: string;
  secretKey?: string;
  mode?: string;
}

export interface KusoVolume {
  name: string;
  mountPath: string;
  sizeGi?: number;
  storageClass?: string;
  accessMode?: string;
  backup?: KusoVolumeBackup;
}

export interface KusoServiceGithubSpec {
  installationId?: number;
}

export interface KusoServicePreviews {
  disabled?: boolean;
  seed?: string;
}

export interface KusoReleaseSpec {
  command?: string[];
  timeoutSeconds?: number;
  rehearse?: boolean;
}

export interface KusoServiceUptime {
  disabled?: boolean;
  path?: string;
}

export interface KusoServiceVerify {
  window?: string;
  guard?: boolean;
  checks?: KusoVerifyCheck[];
}

export interface KusoIPAllowList {
  ranges?: string[];
  behindProxy?: boolean;
}

export interface KusoMaintenance {
  enabled?: boolean;
  message?: string;
  retryAfterSeconds?: number;
}

export interface KusoPullRequest {
  number?: number;
  headRef?: string;
}

export interface KusoTTL {
  expiresAt?: string;
}

export interface KusoAutoscaling {
  enabled?: boolean;
  minReplicas?: number;
  maxReplicas?: number;
  targetCPUUtilizationPercentage?: number;
  scaleUpStabilizationSeconds?: number;
  scaleUpPods?: number;
  scaleUpPercent?: number;
  scaleDownStabilizationSeconds?: number;
}

export interface KusoEnvSleep {
  enabled?: boolean;
  serveStale?: boolean;
}

export interface KusoWildcardDomain {
  host: string;
  tlsSecret?: string;
}

export interface KusoDomainRoute extends KusoDomainRules {
  host: string;
}

export interface KusoEnvFile {
  path: string;
  content?: string;
  secret?: string;
  secretKey?: string;
  mode?: number;
}

export interface KusoEnvOverrides {
  fields?: string[];
  varsUnset?: string[];
  buildArgs?: Record<string, string>;
}

export interface KusoWorkloadLabels {
  service?: string;
  kind?: string;
}

export interface KusoSecretKeyRef {
  name?: string;
  key?: string;
}

export interface KusoBackup {
  schedule?: string;
  retentionDays: number;
  bucket?: string;
  image?: string;
  scratchSizeLimit?: string;
  pitr?: KusoBackupPITR;
  exempt?: boolean;
}

export interface KusoAddonExternal {
  secretName?: string;
  secretKeys?: string[];
}

export interface KusoAddonPooler {
  enabled?: boolean;
  authMode?: string;
  instancePooler?: boolean;
  externalBackend?: boolean;
  host?: string;
  port?: number;
  poolSize?: number;
  maxUserConnections?: number;
  maxDbConnections?: number;
  serverTLSSslmode?: string;
  direct?: boolean;
}

export interface KusoAddonPublicTCP {
  enabled?: boolean;
  port?: number;
  sourceRanges?: string[];
  maxConnections?: number;
}

export interface KusoAddonWebUI {
  enabled?: boolean;
}

export interface KusoAddonImagePin {
  image: string;
  digest: string;
}

export interface KusoAddonRestoreFrom {
  id: string;
  sourceAddon: string;
  prefix: string;
  generation: string;
  base: string;
  targetTime: string;
  bucket?: string;
  image: string;
  keySecret: string;
  s3Secret: string;
  finished?: boolean;
}

export interface KusoRunEnv {
  name: string;
  value?: string;
  valueFrom?: Record<string, unknown>;
}

export interface KusoCronOnFailure {
  webhookURL?: string;
  secretRef?: KusoSecretKeyRef;
}

export interface RepoRef {
  url: string;
  defaultBranch?: string;
  path?: string;
}

export interface GitHubInstallationRef {
  installationId?: number;
}

export interface PreviewsSettings {
  enabled: boolean;
  ttlDays?: number;
  baseDomain?: string;
  branchEnvs?: BranchEnvsSettings;
  reclaimAfterDays?: number;
}

export interface PreviewsPatch {
  enabled?: boolean;
  ttlDays?: number;
  baseDomain?: string;
  basicAuthSecret?: string;
  skipDrafts?: boolean;
  requireLabel?: string;
  branchEnvs?: BranchEnvsSettings;
  reclaimAfterDays?: number;
}

export interface DependencyUpdatesPatch {
  enabled?: boolean;
  automerge?: string;
  clear?: boolean;
}

export interface UptimePatch {
  disabled?: boolean;
  path?: string;
}

export interface RequestLimitsPatch {
  maxConcurrent?: number;
  ratePerSecond?: number;
  burst?: number;
}

export interface ConfigAsCodePatch {
  enabled?: boolean;
  allowPrune?: boolean;
}

export interface ServiceRepoSpec {
  url?: string;
  path?: string;
  provider?: string;
  defaultBranch?: string;
  token?: string;
}

export interface ServiceDomain extends DomainRules {
  host?: string;
  tls?: boolean;
  tlsSecret?: string;
}

export interface EnvVar {
  name: string;
  value?: string;
  valueFrom?: Record<string, unknown>;
}

export interface ServiceScale {
  min?: number;
  max?: number;
  targetCPU?: number;
  scaleUpStabilizationSeconds?: number;
  scaleUpPods?: number;
  scaleUpPercent?: number;
  scaleDownStabilizationSeconds?: number;
}

export interface ServiceSleep {
  enabled?: boolean;
  afterMinutes?: number;
  nonProduction?: string;
  serveStale?: boolean;
}

export interface ServiceStatic {
  builderImage?: string;
  runtimeImage?: string;
  buildCmd?: string;
  outputDir?: string;
}

export interface ServiceBuildpacks {
  builderImage?: string;
  lifecycleImage?: string;
}

export interface ServiceImage {
  repository?: string;
  tag?: string;
  pullSecret?: string;
}

export interface ServiceRelease {
  command?: string[];
  timeoutSeconds?: number;
  rehearse?: boolean;
}

export interface ServiceSecurityContext {
  capabilities?: ServiceCapabilities;
  allowPrivilegeEscalation?: boolean;
  hostUsers?: boolean;
}

export interface EnvValue {
  name: string;
  value: string;
}

export interface PatchScaleRequest {
  min?: number;
  max?: number;
  targetCPU?: number;
  scaleUpStabilizationSeconds?: number;
  scaleUpPods?: number;
  scaleUpPercent?: number;
  scaleDownStabilizationSeconds?: number;
}

export interface PatchSleepRequest {
  enabled?: boolean;
  afterMinutes?: number;
  wakeOn?: PatchWakeOnRequest;
  nonProduction?: string;
  serveStale?: boolean;
}

export interface PatchPlacementRequest {
  labels?: Record<string, string>;
  nodes?: string[];
  clear?: boolean;
}

export interface VolumePatch {
  name: string;
  mountPath: string;
  sizeGi?: number;
  storageClass?: string;
  accessMode?: string;
  backup?: VolumeBackupPatch;
}

export interface PatchRepoRequest {
  url?: string;
  branch?: string;
  path?: string;
  installationId?: number;
  provider?: string;
  token?: string;
}

export interface PatchPreviewsRequest {
  disabled: boolean;
  clear?: boolean;
}

export interface ServiceImageSpec {
  repository?: string;
  tag?: string;
  pullSecret?: string;
}

export interface PatchReleaseRequest {
  command?: string[];
  timeoutSeconds?: number;
  clear?: boolean;
  rehearse?: boolean;
}

export interface UpdateVerifySpec {
  window?: string;
  guard?: boolean;
  checks?: VerifyCheck[];
}

export interface AddonExternalSpec {
  secretName?: string;
  secretKeys?: string[];
}

export interface AddonPoolerSpec {
  enabled: boolean;
  externalBackend?: boolean;
  host?: string;
  port?: number;
  poolSize?: number;
}

export interface Placement {
  labels?: Record<string, string>;
  nodes?: string[];
}

export interface UpdateAddonBackup {
  schedule?: string;
  retentionDays?: number;
  bucket?: string;
  exempt?: boolean;
}

export interface AddonPoolerPatch {
  enabled?: boolean;
  externalBackend?: boolean;
  host?: string;
  port?: number;
  poolSize?: number;
}

export interface KusoBranchEnvsSpec {
  pattern?: string;
  ttl?: string;
  max?: number;
}

export interface KusoEnvironmentIsolation {
  addons?: Record<string, string>;
  sharedKeys?: string;
  serviceSecrets?: string;
  s3ReadWrite?: boolean;
}

export interface KusoEnvironmentTTL {
  expiresAt?: string;
  idleAfter?: string;
}

export interface KusoDomainRules {
  path?: string;
  stripPath?: boolean;
  redirectTo?: string;
  headers?: Record<string, string>;
}

export interface KusoServiceWake {
  excludePaths?: string[];
}

export interface KusoCapabilities {
  add?: string[];
}

export interface KusoVolumeBackup {
  enabled: boolean;
  schedule?: string;
  retentionDays?: number;
  stopDuring?: boolean;
}

export interface KusoVerifyCheck {
  path: string;
  status?: number;
  contains?: string;
  timeoutSeconds?: number;
}

export interface KusoBackupPITR {
  enabled: boolean;
}

export interface BranchEnvsSettings {
  pattern: string;
  ttl?: string;
  max?: number;
}

export interface DomainRules {
  path?: string;
  stripPath?: boolean;
  redirectTo?: string;
  headers?: Record<string, string>;
}

export interface ServiceCapabilities {
  add?: string[];
}

export interface PatchWakeOnRequest {
  excludePaths?: string[];
  clear?: boolean;
}

export interface VolumeBackupPatch {
  enabled: boolean;
  schedule?: string;
  retentionDays?: number;
  stopDuring?: boolean;
}

export interface VerifyCheck {
  path: string;
  status?: number;
  contains?: string;
  timeoutSeconds?: number;
}
