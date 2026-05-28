# Changelog archive

Older release entries split out of the main CHANGELOG.md once it grew past 50 releases. Promoted out of the main file release-by-release.

## [0.9.57] — 2026-05-08

### 🐛 Bug Fixes
- Fix two regressions ([595caec](https://github.com/sislelabs/kuso/commit/595caecc71611a722c68453dcb165274fbed57fb))

## [0.9.56] — 2026-05-08

### Other
- Build: lighter kaniko + capture OOMKilled in failure reason ([fc6e587](https://github.com/sislelabs/kuso/commit/fc6e58729bb177a69607b86102d845c9dc0c42a0))

## [0.9.55] — 2026-05-08

### Other
- Ux: drop redeploy split-button + widen settings rows ([71559a8](https://github.com/sislelabs/kuso/commit/71559a881db905e1ab78430d301d21e48521df18))

## [0.9.54] — 2026-05-08

### Other
- Gh: smarter, more resilient build-trigger flow ([a366108](https://github.com/sislelabs/kuso/commit/a3661088d909cbc897035c7a4bd2add19ee4e2be))

## [0.9.53] — 2026-05-08

### Other
- Ux: deep review pass — 20 fixes across surface ([6ba8cbf](https://github.com/sislelabs/kuso/commit/6ba8cbf19094732e5bebf9de2eab2dd1d2dc0016))

## [0.9.52] — 2026-05-08

### 👷 CI
- Ci: register react-hooks plugin + fix 22 lint errors ([e403395](https://github.com/sislelabs/kuso/commit/e40339555eb80d6b8039ece743d4c44fa12f2352))

## [0.9.51] — 2026-05-08

### 🐛 Bug Fixes
- Fix(env-switcher): always set ?env=<name>, even for production ([b855bdd](https://github.com/sislelabs/kuso/commit/b855bdd34e8d19bc78ef982edf6f0574cfc33f65))

## [0.9.50] — 2026-05-08

### 🐛 Bug Fixes
- Fix(env-switcher): rows are real <a href> links ([4709b67](https://github.com/sislelabs/kuso/commit/4709b674578446891b986cf4f39705ebac673e8c))

## [0.9.49] — 2026-05-08

### 🐛 Bug Fixes
- Fix(env-switcher): roll-our-own dropdown, both directions work ([a0a8df3](https://github.com/sislelabs/kuso/commit/a0a8df35e52ac54e12a948a61c535814be5c742f))

## [0.9.48] — 2026-05-08

### 🐛 Bug Fixes
- Fix(ui): drop discard-changes prompt + plain-button env switcher ([c4246e9](https://github.com/sislelabs/kuso/commit/c4246e967ee783e3040aea2ae26be11b6eaea79f))

## [0.9.47] — 2026-05-08

### 🐛 Bug Fixes
- Fix(envs): clone service envVars too; switcher click; pulse on running build ([0701d84](https://github.com/sislelabs/kuso/commit/0701d84e45538a492d7662ee40a9c73d4b13160a))

## [0.9.46] — 2026-05-08

### 🐛 Bug Fixes
- Fix(envs): cloned env CR uses -production suffix, not bare service name ([410161e](https://github.com/sislelabs/kuso/commit/410161e32c5f4605f7fbc52363706982755e1f38))

## [0.9.45] — 2026-05-07

### 🐛 Bug Fixes
- Fix(envs): clone sibling URLs + image, dedupe env CR name + host ([7568864](https://github.com/sislelabs/kuso/commit/7568864ad6cfb976d312b95065c7d2d4d7e8363a))

## [0.9.44] — 2026-05-07

### ✨ Features
- Feat(envs): non-prod banner + per-env branch input + previews copy ([c0d9912](https://github.com/sislelabs/kuso/commit/c0d9912ab820f239322a583a9f3402e33bbce229))

## [0.9.43] — 2026-05-07

### ✨ Features
- Feat(envs): project-level environment groups with addon mirroring ([efafe68](https://github.com/sislelabs/kuso/commit/efafe6839ca8c40a21a2fe9b3ad1946dd579c4e5))

## [0.9.42] — 2026-05-07

### ✨ Features
- Feat(settings/github): rich App status with installations + repo coverage ([7aaa5b3](https://github.com/sislelabs/kuso/commit/7aaa5b39c7b43822d16157600ebe3e55aa355bb9))

## [0.9.41] — 2026-05-07

### 🐛 Bug Fixes
- Fix(canvas): status border honors prod pod, not pending/queued builds ([3d4f34c](https://github.com/sislelabs/kuso/commit/3d4f34c372686bae84d582c4ed5d646a20b6be14))

## [0.9.40] — 2026-05-07

### 🐛 Bug Fixes
- Fix(deep-review-5): close 22 scalability + UX findings from second deep review ([ad7ffff](https://github.com/sislelabs/kuso/commit/ad7ffffe25c327d94f872ed0f7a01b7cd15b3d33))

## [0.9.39] — 2026-05-07

### ✨ Features
- Feat(notifications): clear-all button in the bell dropdown ([8208913](https://github.com/sislelabs/kuso/commit/820891342fdc92b595f015f6c31b34cbc83a7532))

### 🐛 Bug Fixes
- Fix(metrics-scrape): rotate kuso-server too; clamp Prometheus secret mount ([762184d](https://github.com/sislelabs/kuso/commit/762184d9cfbc4d5595e2243f70122d706e1f6cd9))
- Fix(deep-review-4): close trailing items from the deep-review batch ([28c1ea5](https://github.com/sislelabs/kuso/commit/28c1ea5d5d344a65fc92d02e7632c58172941ada))
- Fix(deep-review-3): close audit findings from post-batch review ([ebb4b0d](https://github.com/sislelabs/kuso/commit/ebb4b0d920b79d21375e935357c84ed8878600fd))
- Fix(deep-review-2): CNPG default, real backup/restore, token invalidation, settings UX ([4a6a5ef](https://github.com/sislelabs/kuso/commit/4a6a5efc2c97f785f0d0988a10c194bfeea6cf82))
- Fix(deep-review): close ~30 audit findings across data, kube, security, UX ([b92cd20](https://github.com/sislelabs/kuso/commit/b92cd207fa81cd9402be554e50c3a16403b1df7f))

### 🧪 Tests
- Test(kube): refresh CRD golden snapshots for v0.9.39 ([7098b46](https://github.com/sislelabs/kuso/commit/7098b467639a2356091f2e92dcc2289817fdb244))

## [0.9.38] — 2026-05-07

### 🐛 Bug Fixes
- Fix(addons): unbreak helm parse — \${{ }} in comments tripped Go templates ([e45eb61](https://github.com/sislelabs/kuso/commit/e45eb61a48bf176d826a47f67595f5991c9e904f))

## [0.9.37] — 2026-05-07

### ✨ Features
- Feat(addons): ship Mailpit + NATS + MeiliSearch + ClickHouse ([a040e58](https://github.com/sislelabs/kuso/commit/a040e584fefd452208e8a3018472200384d0542b))

### 📝 Docs
- Docs: reposition kuso as multi-node, Postgres-backed, HA-capable ([6a8a44b](https://github.com/sislelabs/kuso/commit/6a8a44b4ad2a2e0205a34fb13e2470fa39f61de1))

## [0.9.36] — 2026-05-07

### ✨ Features
- Feat(ha): kuso-server runs on worker nodes via kuso-k3s-token Secret ([2f793a6](https://github.com/sislelabs/kuso/commit/2f793a68e7262b98fa777002da59a04bc37fbec4))

## [0.9.35] — 2026-05-07

### 🐛 Bug Fixes
- Fix(builds): chart-level no-op gate stops resurrection of done builds ([255961a](https://github.com/sislelabs/kuso/commit/255961a5be6636058d3da56fdb0e9335386b5de2))

## [0.9.34] — 2026-05-07

### 🐛 Bug Fixes
- Fix(logs): copy-friendly build logs ([94534ed](https://github.com/sislelabs/kuso/commit/94534ed3372d0d62d6ac6d6f56981c33b5242caf))

## [0.9.33] — 2026-05-07

### 🐛 Bug Fixes
- Fix(builds): tighten pending→running chip latency ([6f6c4f8](https://github.com/sislelabs/kuso/commit/6f6c4f80f4d20969510d2af7af32e5e9c77e50f3))

## [0.9.32] — 2026-05-07

### 🐛 Bug Fixes
- Fix(builds): GitHub installation falls back to service-level ([29f841b](https://github.com/sislelabs/kuso/commit/29f841bdf508ce5bfd8041c336c3ab713f4350ec))

## [0.9.31] — 2026-05-07

### 🐛 Bug Fixes
- Fix(env-dialog): branch field references the picked service's repo ([a3e8653](https://github.com/sislelabs/kuso/commit/a3e865335c9c8fec76671f4f993b18a0cf874e57))

## [0.9.30] — 2026-05-07

### 🐛 Bug Fixes
- Fix(settings/builds): preset cards show real headroom math ([70581ac](https://github.com/sislelabs/kuso/commit/70581ac275066fb452c64b51724977deef496823))

## [0.9.29] — 2026-05-07

### 🐛 Bug Fixes
- Fix(builds): queue at cap-hit instead of returning 409 ([148c9f8](https://github.com/sislelabs/kuso/commit/148c9f8dc7cd36f4062b493de87edc978c39a3f3))

## [0.9.28] — 2026-05-07

### 🐛 Bug Fixes
- Fix(builds): orphaned cancelled-build pods don't block the cap ([c491067](https://github.com/sislelabs/kuso/commit/c49106721b9ee2a3f5dd2192ea26a7e82efb3e8e))

## [0.9.27] — 2026-05-07

### 🐛 Bug Fixes
- Fix(logs): swallow transient "container is waiting" lines while build pod boots ([399cbab](https://github.com/sislelabs/kuso/commit/399cbab48ca089303ac8d508c98f3f06078df944))

## [0.9.26] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): flag rolloutPending during helm-operator reconcile lag ([7502832](https://github.com/sislelabs/kuso/commit/750283243eed46414c6c971e10ff015af12ffdc9))

## [0.9.25] — 2026-05-07

### ✨ Features
- Feat(chart): zero-downtime env rollouts with readinessProbe + maxSurge=1 ([81f9b4b](https://github.com/sislelabs/kuso/commit/81f9b4b4b3c007a87c7eb533ae52231b8ed27cdc))

### 🐛 Bug Fixes
- Fix(drift-banner): rolling-out beats out-of-date; honest copy ([b5a5f3d](https://github.com/sislelabs/kuso/commit/b5a5f3de5d164889f01012f1ccb49008b2d3e505))

## [0.9.24] — 2026-05-07

### 🐛 Bug Fixes
- Fix(env-editor): banner only fires from local save, never from server-side lastRolloutAt ([0133194](https://github.com/sislelabs/kuso/commit/01331940150b25bb054d8ff1edc1dc052427bae4))

## [0.9.23] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): only emit lastRolloutAt when there's a recent actual edit ([550716e](https://github.com/sislelabs/kuso/commit/550716ee94579ad5ac8728ee0ee510883fbfda60))

## [0.9.22] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): banner survives refresh + ACTIVE chip flips on build success ([2085aaf](https://github.com/sislelabs/kuso/commit/2085aaf0872d0ca0c49c4654f9826d3d5e3ae3aa))

## [0.9.21] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): pod-creation-time vs last-spec-edit makes badge survive refresh ([c396670](https://github.com/sislelabs/kuso/commit/c396670fc28b70de77cf3926e69c62058e5ab8f5))

## [0.9.20] — 2026-05-07

### 🐛 Bug Fixes
- Fix(env-editor): sticky 60s banner after save so users see rollout signal ([fd4cee8](https://github.com/sislelabs/kuso/commit/fd4cee8ad2a3101482ca6952531f149e73e3729f))

## [0.9.19] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): compare env CR spec against running pod, not deployment template ([6382433](https://github.com/sislelabs/kuso/commit/63824330a237909e93a715606a98cfae2f267c33))

## [0.9.18] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): derive RolloutPending from Deployment, not env-CR observedGeneration ([185f1d1](https://github.com/sislelabs/kuso/commit/185f1d1f60c3bf724bc2b70ade1baaa86bdfcba4))

## [0.9.17] — 2026-05-07

### 🐛 Bug Fixes
- Fix(logs/builds): cancel survives operator restart, friendlier pod-not-found ([d5c741c](https://github.com/sislelabs/kuso/commit/d5c741c76fa412e221ba73f4c0d83e8dcf152896))

## [0.9.16] — 2026-05-07

### 🐛 Bug Fixes
- Fix(http): make statusRecorder a Hijacker so WS upgrades work ([d0cd35f](https://github.com/sislelabs/kuso/commit/d0cd35f2c039cd01409595651ed095bf5181ed47))

## [0.9.15] — 2026-05-07

### 🐛 Bug Fixes
- Fix(logs): clean WS close + suppress reconnect after end-of-stream ([398b44b](https://github.com/sislelabs/kuso/commit/398b44b87dd2090acfa8cddebd4859da6ededf51))

## [0.9.14] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): correct env label key (env, not env-kind) ([acf0552](https://github.com/sislelabs/kuso/commit/acf0552a54ff9b11122c8f8c399c6ebb5fdb125f))

## [0.9.13] — 2026-05-07

### 🐛 Bug Fixes
- Fix: tab padding, settings-row hint overlap, drift label-selector miss ([43c5846](https://github.com/sislelabs/kuso/commit/43c5846b860783eb028da3ebba7096254d7d8163))

## [0.9.12] — 2026-05-07

### 🐛 Bug Fixes
- Fix: env editor focus loss, build-log "connection lost", drift invalidate-on-save ([99ec110](https://github.com/sislelabs/kuso/commit/99ec11004616e9fe1b9e8066a54567f566f0e834))

## [0.9.11] — 2026-05-07

### ✨ Features
- Feat(drift): compare env CR ↔ live deployment, surface "out of date" ([563800a](https://github.com/sislelabs/kuso/commit/563800a81adef89eae73f2c7748ebe479ba10dff))

### 🐛 Bug Fixes
- Fix(kusoproject): quota.enabled default → false ([e8cf2e2](https://github.com/sislelabs/kuso/commit/e8cf2e2e23fe1fd07dbec469818665319c9a25bf))

## [0.9.10] — 2026-05-07

### 🐛 Bug Fixes
- Fix: NetworkPolicy podSelector cluster wipe + audit follow-ups ([108a5a5](https://github.com/sislelabs/kuso/commit/108a5a50e4f4b5b374bd351544ea8aa9a44210b6))

## [0.9.9] — 2026-05-06

### ✨ Features
- Feat: parallel-run sweep — leader election, ha addon, node bootstrap, metrics, network policies ([c6921b9](https://github.com/sislelabs/kuso/commit/c6921b97c37d6ac6d34045a845e0b8aa1508ab06))

### 🐛 Bug Fixes
- Fix: T1-E + T2-A + T2-C + T2-D + T2-F + T2-H + T2-K + T2-J + S-8 + log search bug + perf hardening ([f323140](https://github.com/sislelabs/kuso/commit/f323140b970b116b7fac5dcd753bae95e3cef08f))
- Fix: triage T1 (concurrent builds, RBAC gap, project cascade, addon retain) + perf hardening ([de74a24](https://github.com/sislelabs/kuso/commit/de74a24281d89e67d43e9513528f20f6471a34cd))
- Fix: NotificationsButton conditional-hook bug + stale audit comment ([4dc1de2](https://github.com/sislelabs/kuso/commit/4dc1de2337435fd714195a51fb74a6e1d52db38e))
- Fix(security): rework after audit re-review ([4b997a2](https://github.com/sislelabs/kuso/commit/4b997a233aef90c90648efe2e02c42873888c8d2))
- Fix(security): triage audit's P0 + P1 findings ([e41723b](https://github.com/sislelabs/kuso/commit/e41723bf2312c6ed6520d6b727d698b5778afb69))
- Fix(env): per-var edits now propagate to env CR + drift indicator ([dbe23ff](https://github.com/sislelabs/kuso/commit/dbe23ffc902df023c3a46c5a9c439e10666a4610))
- Fix(security): P0-1 BackupsHandler — gate all six methods ([bf0d72a](https://github.com/sislelabs/kuso/commit/bf0d72a5bf28b893d1e6d725d3a91b8c2bc20027))

## [0.9.8] — 2026-05-06

### 🐛 Bug Fixes
- Fix(security): plug audit P0s — auth gates, redirect, signing, broken delete ([bc35380](https://github.com/sislelabs/kuso/commit/bc353808ff2f5f8a9247e40acc8bb860d2224af0))

## [0.9.7] — 2026-05-06

### ✨ Features
- Feat(env): auto-detect missing env vars at build + crash time ([169a845](https://github.com/sislelabs/kuso/commit/169a845b0a5b52a4e9fca27cc7645e364ef7910c))

## [0.9.6] — 2026-05-06

### 🐛 Bug Fixes
- Fix(domains): use Mozilla public-suffix list for FQDN check + skip stable nixpacks ship ([3655e78](https://github.com/sislelabs/kuso/commit/3655e780ffbaeddfee47286f67ffd8b5288f208c))

## [0.9.5] — 2026-05-06

### 🐛 Bug Fixes
- Fix(domains): reject non-public FQDNs at edit + filter from ingress TLS ([f6fbe68](https://github.com/sislelabs/kuso/commit/f6fbe6854d15d47f5af2714b1a33af5f8b92049b))

## [0.9.4] — 2026-05-06

### 🐛 Bug Fixes
- Fix(networking): auto-inject PORT, propagate baseDomain, audit cleanup ([552076b](https://github.com/sislelabs/kuso/commit/552076bb35e19089fb0d234b5f3617189619d33f))

## [0.9.3] — 2026-05-06

### 🐛 Bug Fixes
- Fix(projects): live-services count was inflated by desired>0 ([a901500](https://github.com/sislelabs/kuso/commit/a9015008be1c591d09ae94de1d5f4e241d2db682))

## [0.9.2] — 2026-05-06

### ✨ Features
- Feat(settings): admin-tunable build resources + concurrency cap ([39d1456](https://github.com/sislelabs/kuso/commit/39d14566387df43336d7b002fb9c99c45d1d9dbf))

## [0.9.1] — 2026-05-06

### 🐛 Bug Fixes
- Fix(builds): bump kaniko memory limit 1Gi → 2Gi for nixpacks snapshots ([0257cc1](https://github.com/sislelabs/kuso/commit/0257cc1b4983eab8f9a240cd2101cc5c3ab8f6df))
- Fix(install): kusocrons CRD + eager PriorityClass + pod-create race ([7f82f73](https://github.com/sislelabs/kuso/commit/7f82f7308fcaa9d226ac418563475fe21a61ab68))
- Fix(install): drop Secret block from postgres.yaml ([6abc8ea](https://github.com/sislelabs/kuso/commit/6abc8eae60c3e2d06c9d4e55a2b010bd051223fc))

## [0.9.0] — 2026-05-05

### Other
- Release sign + build node pool + CRD schema golden + parity check ([c129fbe](https://github.com/sislelabs/kuso/commit/c129fbe183de005ccaf94b17583d489f4ed0dff2))
- Hygiene: R4 R5 S6 S7 S10 from the v0.8.13 audit ([5c62204](https://github.com/sislelabs/kuso/commit/5c62204f72ffe9766e008607b47cb0cb19a30b6f))
- Deploy: postgres StatefulSet + RollingUpdate for kuso-server ([06b25a4](https://github.com/sislelabs/kuso/commit/06b25a411c443d1c85bbda77b547a81dfc480f31))
- Db: switch from SQLite to Postgres ([b391e0b](https://github.com/sislelabs/kuso/commit/b391e0bb74a2d52ebf90e5e590864993fe6b777b))

### ✨ Features
- Feat(web): Errors tab on the service overlay ([66b7848](https://github.com/sislelabs/kuso/commit/66b78480da89800d8f22cd2d6970391fad870ccd))
- Feat: Sentry-style error feed for deployed services ([82d51bb](https://github.com/sislelabs/kuso/commit/82d51bbb268071bd6892c0a9a6f78296bb598e4b))

## [0.8.13] — 2026-05-05

### Other
- Hardening(security+resilience): authz, ssrf, cancel-respawn, sig-prep ([13703c1](https://github.com/sislelabs/kuso/commit/13703c16710517e88a1dfa02b7d1a0bb77ffccf4))

## [0.8.12] — 2026-05-05

### 🐛 Bug Fixes
- Fix(builds): admission counts legacy-labelled pods + cap kaniko at 1Gi ([a0de3d7](https://github.com/sislelabs/kuso/commit/a0de3d7cf1f3cde04b684da1840aa72ac3631ea2))

## [0.8.11] — 2026-05-05

### 🐛 Bug Fixes
- Fix(canvas): age badge shows latest-build age, not env-CR age ([ff5e07f](https://github.com/sislelabs/kuso/commit/ff5e07fa18c71cc15821f1ab00dbf104543d8cd2))

## [0.8.10] — 2026-05-05

### Other
- Resilience(builds+platform): cluster-truth admission + auto-harden ([e349d73](https://github.com/sislelabs/kuso/commit/e349d73d6b0a2241184914c36eab3231afccb6bd))

## [0.8.9] — 2026-05-05

### ⚡ Performance
- Perf(builds): persistent /nix store + lang dep cache + baked nixpacks image ([1197d84](https://github.com/sislelabs/kuso/commit/1197d8453d4e2f3e49a8e1ab468440839e64fb71))

## [0.8.8] — 2026-05-05

### Other
- Hardening(builds): close TOCTOU, deflake retention, drop spoof surface ([b9df890](https://github.com/sislelabs/kuso/commit/b9df890f9e5982297cd5874bd0b2288d3cb732fb))

## [0.8.7] — 2026-05-05

### 🐛 Bug Fixes
- Fix(builds): gate queued-build kaniko Job on spec.image, not operator ([ca898b7](https://github.com/sislelabs/kuso/commit/ca898b70c30c9c72b24e264bc8db3bdc27bfff93))

## [0.8.6] — 2026-05-05

### ✨ Features
- Feat(builds): real queue + trigger context + pod-phase log frames ([b045a73](https://github.com/sislelabs/kuso/commit/b045a737e0fbc1000da1d214eb06c8a65b3905ed))

## [0.8.5] — 2026-05-05

### ✨ Features
- Feat(builds): coolify-style deployment lifecycle (cancel, dur, log archive) ([7f7a07c](https://github.com/sislelabs/kuso/commit/7f7a07c7073875b1e604ea843b37a04dcde35cd2))

## [0.8.4] — 2026-05-05

### 🐛 Bug Fixes
- Fix(cleanup): skip pods+jobs owned by KusoBuild CRDs ([e05c772](https://github.com/sislelabs/kuso/commit/e05c772da114835242c237494cb3624cc7b6d664))

## [0.8.3] — 2026-05-05

### ✨ Features
- Feat: kuso-server resilience pack + cluster cleanup endpoint ([1a3333f](https://github.com/sislelabs/kuso/commit/1a3333f16b2a72724a8bdfdbfe6bfab638a0b18a))

### 🧹 Chores
- Chore: post-review batch 2 — backup default, golden tests, delta ops, shared-addons doc ([cc7111f](https://github.com/sislelabs/kuso/commit/cc7111f3ed180b0d94e9a99c94bf3919ed059393))

## [0.8.2] — 2026-05-05

### 🐛 Bug Fixes
- Fix(canvas+ui): cron side panel, neutral border, uptime fallback, ([6a9e912](https://github.com/sislelabs/kuso/commit/6a9e91226e8b78bfec5cf9871dd806f2f625b35a))

## [0.8.1] — 2026-05-05

### ✨ Features
- Feat: mobile UX + cron edit overlay + CLI parity for v0.8 ([d264704](https://github.com/sislelabs/kuso/commit/d264704baec7aceb8ffede29744fe4c3ae00e958))

### 🧹 Chores
- Chore: import other-agent changes — informer cache + docs + LE-prod default ([738bd74](https://github.com/sislelabs/kuso/commit/738bd74781140c26e59bf7e598b782ea6351bf8d))

## [0.8.0] — 2026-05-05

### ✨ Features
- Feat: cron canvas node + friendly schedule picker + MinIO addon ([b80665c](https://github.com/sislelabs/kuso/commit/b80665cd387f417846520f29db7ae6c5561e2df4))

## [0.7.56] — 2026-05-05

### ✨ Features
- Feat(services): internal-only toggle skips Ingress ([c2ec390](https://github.com/sislelabs/kuso/commit/c2ec3907816393031f238c78bd8b166675b6dc2a))

## [0.7.55] — 2026-05-05

### ✨ Features
- Feat: canvas custom-domain URL + project-level always-on toggle ([f226f6c](https://github.com/sislelabs/kuso/commit/f226f6c6e60daba9752366a93b813a108dc253c8))

## [0.7.54] — 2026-05-05

### ✨ Features
- Feat(addons): instance dropdown lists registered shared servers ([5274e10](https://github.com/sislelabs/kuso/commit/5274e10739beab5702faa7e838f1da888167aef6))

## [0.7.53] — 2026-05-05

### ✨ Features
- Feat(addons): backup schedule + retention via API + UI ([f054ee7](https://github.com/sislelabs/kuso/commit/f054ee7988e773fef4b7569afddcc4e291079be5))

## [0.7.52] — 2026-05-05

### 🐛 Bug Fixes
- Fix(s3-backup): restore reads conn from <release>-conn Secret ([d857ab3](https://github.com/sislelabs/kuso/commit/d857ab3b8f757f1fd17324e06770de488087752f))

## [0.7.51] — 2026-05-05

### 🐛 Bug Fixes
- Fix(s3-backup): three bugs found while testing against a self-hosted S3 ([15582b2](https://github.com/sislelabs/kuso/commit/15582b2384283fa8ec56813408fa6b29f78d2868))

## [0.7.50] — 2026-05-05

### ✨ Features
- Feat(crd): allow KusoEnvironment.spec.additionalHosts ([49fa230](https://github.com/sislelabs/kuso/commit/49fa230bae94e13e77c4b845b258ad699b7eebe2))

### 🐛 Bug Fixes
- Fix(envvars): reserve PORT / HOSTNAME / KUBERNETES_* ([61aed3e](https://github.com/sislelabs/kuso/commit/61aed3ede3fa13a48e3c1646f8d39296ecfd47e2))

## [0.7.49] — 2026-05-05

### ✨ Features
- Feat(domains): end-to-end custom domain support ([570037c](https://github.com/sislelabs/kuso/commit/570037ce3985f2c49dc9211984efe72204f3c06f))

## [0.7.48] — 2026-05-05

### 🐛 Bug Fixes
- Fix(settings): persistent save errors + add/remove domains list ([a720c35](https://github.com/sislelabs/kuso/commit/a720c350355db6f553b4a7e8131b8025cf7fd83b))

## [0.7.47] — 2026-05-05

### Other
- Ui(buttons): lighten primary CTA in light mode ([71efc44](https://github.com/sislelabs/kuso/commit/71efc44002ec50a27308b204a9304e8b50a11db2))

## [0.7.46] — 2026-05-05

### 🐛 Bug Fixes
- Fix(invite): generalize parsePathname so /invite/<token> resolves ([d646187](https://github.com/sislelabs/kuso/commit/d646187dec1c1849db265848f05179f94c044816))

## [0.7.45] — 2026-05-05

### 🐛 Bug Fixes
- Fix(invite): read token from URL pathname, not Next's build placeholder ([dbf716b](https://github.com/sislelabs/kuso/commit/dbf716b3ae284ea75c1ca8798269f6935b97bcb7))

## [0.7.44] — 2026-05-04

### 🐛 Bug Fixes
- Fix(envvars): keep PORT in the ref picker ([6234990](https://github.com/sislelabs/kuso/commit/6234990699c532b87780bd37cf970a79a4150181))

## [0.7.43] — 2026-05-04

### ✨ Features
- Feat: service display name + slim env-ref picker ([2cf631b](https://github.com/sislelabs/kuso/commit/2cf631b4fcce999309d2c5d93c758daab84f2bea))

## [0.7.42] — 2026-05-04

### ✨ Features
- Feat(canvas): drag-to-connect + PUBLIC_URL/PUBLIC_HOST refs ([25332ed](https://github.com/sislelabs/kuso/commit/25332ed1828735bdd9f4808e5ece9358353a5d8e))

## [0.7.41] — 2026-05-04

### ✨ Features
- Feat(updates): add manual "Check for updates" button ([4ee5653](https://github.com/sislelabs/kuso/commit/4ee56539098f5c34234d73f2c1cc7b2c5fec1107))

## [0.7.40] — 2026-05-04

### 🐛 Bug Fixes
- Fix(projects): propagate service-level port + envVars to environments ([cd594bb](https://github.com/sislelabs/kuso/commit/cd594bb1f48ffe7ef294f6fc9a897ea729796bd5))

## [0.7.39] — 2026-05-04

### ✨ Features
- Feat(builds): supersede in-flight builds when a new one starts ([7e03acf](https://github.com/sislelabs/kuso/commit/7e03acf442713328ddd49ae5d07354e5822c9339))

## [0.7.38] — 2026-05-04

### 🔨 Refactors
- Refactor: split monoliths + extract db helpers ([eed3d98](https://github.com/sislelabs/kuso/commit/eed3d981ffbe385637a050bcfa769f873a6195d2))

## [0.7.37] — 2026-05-04

### Other
- Ui(canvas): uptime in header (bigger), build line in footer next to replicas ([3e5c702](https://github.com/sislelabs/kuso/commit/3e5c702eea7aa7808e81ff44d9b41828be148197))

## [0.7.36] — 2026-05-04

### Other
- Ui: notification click-through, service node build line, square inputs ([ff253e7](https://github.com/sislelabs/kuso/commit/ff253e75236a5dd92f5fd9a2c9ed49b7b05191ca))

### ✨ Features
- Feat(builds): multi-language toolchain detection + nixpacks default ([9c7d5ea](https://github.com/sislelabs/kuso/commit/9c7d5eae4cb0706aff1c9e231240b21196c53806))

### 🐛 Bug Fixes
- Fix(builds): bake GOTOOLCHAIN into Dockerfile via sed (kaniko ignores --env at runtime) ([e473b28](https://github.com/sislelabs/kuso/commit/e473b281e76d7f5f46357d0ffae5c3ed7d12efe9))

## [0.7.34] — 2026-05-04

### 🐛 Bug Fixes
- Fix(builds): pin GOTOOLCHAIN to detected go.mod version ([187cb54](https://github.com/sislelabs/kuso/commit/187cb548504178069da323cf4e3aaf56b1decc3c))

## [0.7.33] — 2026-05-04

### Other
- Canvas: fold latest-build state into service-node color ([581ddd5](https://github.com/sislelabs/kuso/commit/581ddd5e4061bbfec4464c290525df906c0613b7))

## [0.7.32] — 2026-05-04

### 🐛 Bug Fixes
- Fix(canvas): zero-replicas wins over stale phase=building (showed yellow on failed services) ([d1449f2](https://github.com/sislelabs/kuso/commit/d1449f2c0556ee206e21868ed8636a2196968c9d))

## [0.7.31] — 2026-05-04

### Other
- Ui+build: failed canvas state, building yellow, input bg, themed toaster, nixpacks Go ([37fb249](https://github.com/sislelabs/kuso/commit/37fb249f24a822e41b897c9de72192ad12dad571))

## [0.7.30] — 2026-05-04

### Other
- Ui: default Button variant is now sage (positive action) ([f0a523e](https://github.com/sislelabs/kuso/commit/f0a523e132f31b0483d0712c2421456681f4538b))

## [0.7.29] — 2026-05-04

### Other
- Ui: drop ACTIVE pill, replicas color by load, add uptime + addon info ([bc9477a](https://github.com/sislelabs/kuso/commit/bc9477a52ff37c8f279682d5e467cbe947ee560f))

## [0.7.28] — 2026-05-04

### Other
- Ui: orange (#EB6534) is now the universal accent ([f6c65c0](https://github.com/sislelabs/kuso/commit/f6c65c0c4723c5b9ebe5f2ba9fb7272892014226))

## [0.7.27] — 2026-05-04

### Other
- Ui: warm near-black ground (#131200) + slate/sage accents + orange action ([af43acd](https://github.com/sislelabs/kuso/commit/af43acd372c57cc4d422e743a9bb28144326376e))

## [0.7.26] — 2026-05-04

### Other
- Ui: midnight-navy (#011627) surfaces + half-height addon nodes ([cd14e5e](https://github.com/sislelabs/kuso/commit/cd14e5e978a361d02f7a4c93966a5e01b3a24c8b))

## [0.7.25] — 2026-05-04

### Other
- Ui: two-tier CTA system — orange primary, slate-blue secondary, thicker canvas borders ([17e59dc](https://github.com/sislelabs/kuso/commit/17e59dc7d2b416a4b010900306946810797eaec9))

## [0.7.24] — 2026-05-04

### Other
- Ui: solid CTAs use orange (palette complement), not slate-blue ([3b5b285](https://github.com/sislelabs/kuso/commit/3b5b2854ebb66b41d70233475e472031e7d650f6))

## [0.7.23] — 2026-05-04

### Other
- Ui: solid CTAs use slate-blue + cream, not pale periwinkle ([cdd0b08](https://github.com/sislelabs/kuso/commit/cdd0b08dbdf9fbee164463d6fcd6c05962ee59ea))

## [0.7.22] — 2026-05-04

### Other
- Ui: define --border-strong + brighten dark-mode border tokens ([61d72e2](https://github.com/sislelabs/kuso/commit/61d72e2dfa14a8756d991ae6601b240e124c9297))

### 🐛 Bug Fixes
- Fix(install): apply deploy/prometheus.yaml so the Metrics tab populates ([4846110](https://github.com/sislelabs/kuso/commit/4846110ca9a741eda23c609028167843af1b5c77))

## [0.7.21] — 2026-05-04

### Other
- Ui: full-palette dark theme + fixed-height canvas nodes ([f21f2f9](https://github.com/sislelabs/kuso/commit/f21f2f93cec55c4a9e866e57c73c76648fbec9aa))

## [0.7.20] — 2026-05-04

### 🐛 Bug Fixes
- Fix(auth): block app-shell render synchronously for pending users (was flashing settings/popovers) ([a82eb50](https://github.com/sislelabs/kuso/commit/a82eb50e552607c11f426e7f00f78bf5b3544928))

## [0.7.19] — 2026-05-04

### Other
- Release speed + first-OAuth-admin + auto-LE-prod + aubergine palette ([78c8182](https://github.com/sislelabs/kuso/commit/78c8182914596bc63b1ef155fa6f45bfd9a1aae1))

### 🧹 Chores
- Chore: track build/{updater,backup}/ Dockerfile sources (was being swept by /build/ ignore) ([ea5e20f](https://github.com/sislelabs/kuso/commit/ea5e20f79e92c9f9199863e477eba9f9e44fc47e))

## [0.7.18] — 2026-05-04

### 🐛 Bug Fixes
- Fix(config): /api/auth/methods detects GitHub via App fallback too ([fb6e60d](https://github.com/sislelabs/kuso/commit/fb6e60def648e39e32013e2b092e8c83a44c3605))

## [0.7.17] — 2026-05-04

### Other
- Security: close cross-tenant + admin authz gaps from full-project review ([d152f47](https://github.com/sislelabs/kuso/commit/d152f47068bf6b75f15d1ed5219c480ac2eea565))

### ⚡ Performance
- Perf: tier-2 scalability fixes (logdb split, build cap, operator concurrency, registry gc) ([87c24a9](https://github.com/sislelabs/kuso/commit/87c24a9cd8ee15c74ce81bb4b7e5157818659072))
- Perf: tier-1 scalability fixes (Describe cache, build dedup, async webhook) ([4623290](https://github.com/sislelabs/kuso/commit/46232905f65ace78563c438ed1ac1182399f347e))

### ✨ Features
- Feat(web): brand-aligned palette derived from kuso logo ([34ff1e4](https://github.com/sislelabs/kuso/commit/34ff1e494a5a26b15f68fdd889638fea7cb24439))

### 🐛 Bug Fixes
- Fix(release): retry gh release create on transient 502s ([77db565](https://github.com/sislelabs/kuso/commit/77db565262e5aa5731407d39b1c489fe83fae9cc))
- Fix(release): two-phase GH release upload with retries (resists transient 404/422) ([1d5f3e5](https://github.com/sislelabs/kuso/commit/1d5f3e533324d7a7ddc47c0c619873a4df54eefa))
- Fix(auth,install): GitHub sign-in works without re-pasting creds, HTTP→HTTPS redirect ([aef449f](https://github.com/sislelabs/kuso/commit/aef449fcb35a2d31a7deaf3dd0cf46c878b7a436))

## [0.7.16] — 2026-05-04

### 🐛 Bug Fixes
- Fix(release): resolve OPERATOR_VERSION before writing release.json ([2eabe1e](https://github.com/sislelabs/kuso/commit/2eabe1ecc13c1296f753155bdb8c5fc82f86630d))

## [0.7.15] — 2026-05-04

### 🐛 Bug Fixes
- Fix(release): query ghcr for latest existing operator tag (was guessing wrong) ([aff7f44](https://github.com/sislelabs/kuso/commit/aff7f44f98cb06c9a638e76686c415b9229c2fc3))
- Fix(release): pin operator image to last actually-built tag ([569a11b](https://github.com/sislelabs/kuso/commit/569a11b2754d829f99ab9f8fb54c93acdfe5d0fc))

## [0.7.14] — 2026-05-04

### ✨ Features
- Feat(updater): bake updater image into release.json + handle nil RawPost body ([80d7838](https://github.com/sislelabs/kuso/commit/80d783824f762f6e6adf24309e39a2d4c92fec04))

## [0.7.13] — 2026-05-04

### ✨ Features
- Feat(updater): support pinned --version on kuso upgrade + add kuso github configure ([8c1fe3e](https://github.com/sislelabs/kuso/commit/8c1fe3ed6e4766d1959c3f5bd0c5372bd7e5e328))

### 🐛 Bug Fixes
- Fix(release): npm fallback in release.sh + npm cache in CI ([982f820](https://github.com/sislelabs/kuso/commit/982f820aca83cade170557db8f6ef9518bb206e2))
- Fix(release): use --unreleased not --current for GH notes ([607bc15](https://github.com/sislelabs/kuso/commit/607bc159e7a84605b87aa379ae7a070aefe4ced1))

## [0.7.12] — 2026-05-04

### Other
- Release tooling — CI workflow, dry-run, CHANGELOG, cleaner Makefile ([a59bf1f](https://github.com/sislelabs/kuso/commit/a59bf1f12a25aa0fedb3070f732ce2b1811da247))
- Install.sh: point users to /settings/github for App setup ([a592663](https://github.com/sislelabs/kuso/commit/a5926636fc0e0ec623f1b98abac191998161e072))

### 🐛 Bug Fixes
- Fix(release): gate /healthz check behind dry-run too ([2e25a2c](https://github.com/sislelabs/kuso/commit/2e25a2c357ca4daaa02c3a1083b7dca9dcb7a8b4))

## [0.7.11] — 2026-05-04

### Other
- Go.sum: add transitive deps for remotecommand exec (spdystream, flowrate) ([29a9ecb](https://github.com/sislelabs/kuso/commit/29a9ecb932d3cdd84e82de2c4eccf3109267690a))

### 🐛 Bug Fixes
- Fix(cli,install): honor KUSO_INSECURE for staging certs + surface reseeded GitHub App ([4f505a5](https://github.com/sislelabs/kuso/commit/4f505a55c70779dfe3d4d9edf1d0314404fd38aa))
- Fix(install): default KUSO_REF=main and die on CRD failures ([581d2ca](https://github.com/sislelabs/kuso/commit/581d2ca848cf87342024be5dc609d2c86fc97d00))

## [0.7.6] — 2026-05-04

### ✨ Features
- Feat: v0.3.4 — fix builds, persist canvas, bulk env editor, editable settings ([05956ef](https://github.com/sislelabs/kuso/commit/05956efcde861b1f4ff1a474e75199c3d8eff1bb))
- Feat(web): v0.3.3 — drop left sidebar, fold admin items into user menu ([7d6956d](https://github.com/sislelabs/kuso/commit/7d6956d5fbd79d2330c6e3f367a2abec73bd99f0))
- Feat(web): v0.3.2 — overlay sharpness, denser dropdowns, slim sidebar, profile + projects refresh ([1291906](https://github.com/sislelabs/kuso/commit/12919060c94887d8ba3234b8309ddd0661f4124e))
- Feat(web): canvas-only project view, right-click menus, labels-only nodes ([84a032a](https://github.com/sislelabs/kuso/commit/84a032ac8a3d75a2a0d18fe046f1f7a7615c38a8))
- Feat(web): header-as-nav + servers in nav + icon-rail sidebar ([8baa90a](https://github.com/sislelabs/kuso/commit/8baa90a6e79f28cf7216346a07eedb5d3896ada2))
- Feat(web): service overlay panel — clicking a service opens an in-page sheet ([6a69830](https://github.com/sislelabs/kuso/commit/6a698302db8df962a735d1769779b936819d0a12))

### 🐛 Bug Fixes
- Fix(web): cookie wins over localStorage so post-OAuth handoff isn't blocked by stale token ([d797c2d](https://github.com/sislelabs/kuso/commit/d797c2d58f1d541955f5e1010785acd40ee50c30))
- Fix(web): service URL uses short name, canvas zoom + scroll + minimap, sidebar params ([ed7ef7c](https://github.com/sislelabs/kuso/commit/ed7ef7cdee8f154cc1589bfc6a0315ff93a26556))
- Fix(web): read dynamic route params from pathname, not the static-export placeholder ([5408dc8](https://github.com/sislelabs/kuso/commit/5408dc8a24ece58a4527b8a2aac2f1380948d4e7))
- Fix: repo-picker search + dynamic-segment SPA routing ([8962b75](https://github.com/sislelabs/kuso/commit/8962b75641511f2438a10a8bf4442d1ad7ffd986))
- Fix(web): match server's GithubInstallation wire shape ([f91c379](https://github.com/sislelabs/kuso/commit/f91c3795db89443ec6d758213e6fb4ee50ddfcc6))
- Fix(spa): resolve Next.js export layout for /projects/new + sibling routes ([7075041](https://github.com/sislelabs/kuso/commit/7075041640aeef8ed52d4f222bee3cef1d6e5df1))
- Fix(web): hydrate JWT from cookie on first load after OAuth callback ([ad5c078](https://github.com/sislelabs/kuso/commit/ad5c07820c850e8ddacf724dcb01d3515dcafd91))

### 📝 Docs
- Docs: extend CLAUDE.md with architecture cheatsheet + active roadmap ([e58079e](https://github.com/sislelabs/kuso/commit/e58079e9dba3e054dbdf31c3afb3d9f3de4466ad))

## [0.2.1] — 2026-05-02

### ✨ Features
- Feat(web): Phase H - cmd palette + landing page ([d678d0b](https://github.com/sislelabs/kuso/commit/d678d0b159f72fd866f794547a7d9b0dbe2aac94))
- Feat(web): Phase G - canvas (React Flow) ([bbc6e0c](https://github.com/sislelabs/kuso/commit/bbc6e0c8af4ae840c99e38909d451dd334624dcf))
- Feat: Phase F - project creation fast path + Next default cutover ([94ac383](https://github.com/sislelabs/kuso/commit/94ac3839167efc55ea3f7e7fc06f5f479799bef6))
- Feat: Phase E - backend additions + var-ref parser ([5a74def](https://github.com/sislelabs/kuso/commit/5a74def4843fcfc759a5698edc78af7498382bc3))
- Feat: Phase D - WebSocket log streaming ([4ac29e2](https://github.com/sislelabs/kuso/commit/4ac29e2a62ea699baae0336ddbfc5cec892de318))
- Feat(web): Phase C - project/service detail, env vars editor, activity, settings ([6b9610a](https://github.com/sislelabs/kuso/commit/6b9610a1d60f8243a4dbfbc617ad7fbdd982ba4d))
- Feat(web): Phase B - app shell + projects list ([6805688](https://github.com/sislelabs/kuso/commit/68056880f00054e64d37df4518c6abe84a0720b7))
- Feat(server-go): dual-embed legacy + next dists, KUSO_FRONTEND switch ([18c42eb](https://github.com/sislelabs/kuso/commit/18c42ebf141daa4446796ca12d1d284959eae024))
- Feat(web): login page with local + GitHub + OAuth2 sign-in ([a8326e5](https://github.com/sislelabs/kuso/commit/a8326e5cfe0878eb290cc3e34786a876088ce9d0))
- Feat(web): AuthGate component and (app) layout ([7f4f3ea](https://github.com/sislelabs/kuso/commit/7f4f3ea9c0e4999c3de0dea8239c596f30db162e))
- Feat(web): auth feature - api, schemas, useSession/useLogin/useSignOut ([92c14ab](https://github.com/sislelabs/kuso/commit/92c14abec586573bd1bef4419eba6761c681f685))
- Feat(web): Logo and ErrorBoundary shared components ([aa76acb](https://github.com/sislelabs/kuso/commit/aa76acb65074edc047d7c0b801e6d112c39084ae))
- Feat(web): port shadcn primitives from reference-app ([51690d4](https://github.com/sislelabs/kuso/commit/51690d48cfdce6f45bc0d30571a86b02625ddb3c))
- Feat(web): api-client wrapper with JWT injection and ApiError ([63882c6](https://github.com/sislelabs/kuso/commit/63882c64429364fbe613061404e2b594df2af0b1))
- Feat(web): root layout with fonts, theme, query client, toaster ([06c5f2f](https://github.com/sislelabs/kuso/commit/06c5f2f967ed7cec20c804e598da886a1c8599d2))
- Feat(web): tailwind 4 + design tokens + cn helper ([d77122b](https://github.com/sislelabs/kuso/commit/d77122bcae2eac97c98ce513a0b825a17c508b91))
- Feat(web): initialize Next.js 16 project scaffold ([160c8e9](https://github.com/sislelabs/kuso/commit/160c8e904c5754d59a8274a90e9f743466ed7333))

### 👷 CI
- Ci: add web/ build job; switch web embed to all: prefix ([da69394](https://github.com/sislelabs/kuso/commit/da69394fc5bbbf34ebd25142083a98e8a98ce72c))

### 📝 Docs
- Docs: README updates for web/ frontend ([6980ac9](https://github.com/sislelabs/kuso/commit/6980ac9643a4a4aaab0463c6110d03277699b8e6))
- Docs: implementation plan for Phase A (web/ scaffold + auth) ([33e27dc](https://github.com/sislelabs/kuso/commit/33e27dc7e6bf0cac6ee3e6890d46b88725b0d9fb))
- Docs: spec for Next.js frontend rewrite with Railway-style UX ([60a9a67](https://github.com/sislelabs/kuso/commit/60a9a67b42dc99bdd0788aa020744329ca3a971e))

### 🧹 Chores
- Chore: delete Vue legacy frontend; collapse dual-embed to single dist ([695d31b](https://github.com/sislelabs/kuso/commit/695d31be419cac9344a758843d9fa443b8628d4e))

## [0.2.0] — 2026-05-02

### Other
- Hack/install.sh: point at deploy/server-go.yaml + Go image ([ebebf8f](https://github.com/sislelabs/kuso/commit/ebebf8f51d13abe5897c8efcb08bc8e06a7afc9e))
- Cli: --yes flag on destructive deletes + --expires-at alias on token create ([e020f28](https://github.com/sislelabs/kuso/commit/e020f282b906630e14a9a8a5ceaf5f71049aefb2))
- Rewrite: prismaTime adapter + admin bootstrap + Hetzner cutover ([8676123](https://github.com/sislelabs/kuso/commit/8676123a95c068a2640fd2aec5816e02413005d8))
- Rewrite: phases 18-22 admin tokens + audit + events + cleanup + SPA ([22c019a](https://github.com/sislelabs/kuso/commit/22c019aff6b9afdaf845ff9c0d90ec48273c515a))
- Rewrite: phases 16-17 github admin endpoints + OAuth sign-in ([23e5b1a](https://github.com/sislelabs/kuso/commit/23e5b1a4734d90815c5098786cc7ed787360a4b7))
- Rewrite: phases 14-15 groups CRUD + notifications ([b3d964e](https://github.com/sislelabs/kuso/commit/b3d964e20155f74198783e4ffdbf11b9e47b7b9b))
- Rewrite: phases 11-13 addons + users CRUD + roles CRUD ([9ab6355](https://github.com/sislelabs/kuso/commit/9ab63551deb213bfa66e7c297491ce4a7f72010d))
- Rewrite: phase 9 config service + phase 10 status service ([cf6f7f8](https://github.com/sislelabs/kuso/commit/cf6f7f8d068cb398dfe24dd3de495f2f88d3a479))
- Rewrite: phase 7 logs + phase 8 admin CRUD + container fixes ([66726e3](https://github.com/sislelabs/kuso/commit/66726e3e0da977b98512b1d247617400aba7abb3))
- Rewrite: phase 6 GitHub App + webhook (push/PR dispatch) ([6d0d318](https://github.com/sislelabs/kuso/commit/6d0d318e4c2c456de96226d8bf6982f6374019ef))
- Rewrite: phase 5 builds (KusoBuild lifecycle + status poller) ([fa6ba6d](https://github.com/sislelabs/kuso/commit/fa6ba6dff851e6fe45d287af474895537c016daa))
- Rewrite: phase 4 secrets + secretsRev (race-free) ([e997d7b](https://github.com/sislelabs/kuso/commit/e997d7bcdf76fcbf514cc8c8106b9d9dfb21f7af))
- Rewrite: phase 3 projects + services + env CRUD ([191cace](https://github.com/sislelabs/kuso/commit/191cace41184cbe522f9e69e9b387736a2cc9c09))
- Rewrite: phase 2 db + auth (login + JWT) ([f35b98e](https://github.com/sislelabs/kuso/commit/f35b98e907495ee17b584cf4a403b07a91e73ea2))
- Rewrite: phase 1 kube client + typed CRD wrappers (#2) ([ad803b2](https://github.com/sislelabs/kuso/commit/ad803b266f5a46284b9db740a5f3b9a8f4655a7d))
- Rewrite: phase 0 scaffold for Go server (server-go/) (#1) ([2a22a3f](https://github.com/sislelabs/kuso/commit/2a22a3ff5c5cd9009ef794998c66f9784b216215))
- Server(v0.2): preview env TTL cleanup reconciler (Phase 6) ([10b87ca](https://github.com/sislelabs/kuso/commit/10b87cab16adce95d34feb5a364da31ae479b6b4))
- Cli + mcp(v0.2): project/service/env/addon surface (Phase 5) ([4f6b259](https://github.com/sislelabs/kuso/commit/4f6b259f5283982e361d74be548ff1cb69070d8d))
- Client(v0.2): projects-first UI redesign (Phase 4) ([7f27a9b](https://github.com/sislelabs/kuso/commit/7f27a9b4dd896f51c71f0fafb0a17006ae11803c))
- Server(v0.2): GitHub App integration (Phase 3) ([62d3153](https://github.com/sislelabs/kuso/commit/62d3153f2480289a3b11e29ea2f26643c0c41a20))
- Server(v0.2): add projects API surface (Phase 2) ([70c1e4a](https://github.com/sislelabs/kuso/commit/70c1e4accc793d2ad458d389da33959c2c42f575))
- Operator(v0.2): replace pipelines/apps CRDs with projects/services/envs/addons ([f69ba4f](https://github.com/sislelabs/kuso/commit/f69ba4fdb5d6a313bd944834fa2948eb5e26f209))

### ✨ Features
- Feat: PATCH /api/projects, buildpacks+static runtimes, OAuth tests, backup, multi-tenancy ([fcd3ada](https://github.com/sislelabs/kuso/commit/fcd3ada2d58019501acdf9050cdc1d45abdb7b83))
- Feat: nixpacks build strategy + correct kaniko paths + helm finalizer name ([338db2c](https://github.com/sislelabs/kuso/commit/338db2cd81c45867a57809320d7fe2475759998d))
- Feat(secrets): per-environment scoping with auto pod-roll on value changes ([f17285b](https://github.com/sislelabs/kuso/commit/f17285ba9f0a5b9e892b3e9563059ffd9ca5714f))
- Feat: install.sh polish + kuso token CRUD + kuso logs ([0335bc2](https://github.com/sislelabs/kuso/commit/0335bc2e5693ad72d65ec2e2aa96e4b82609ec30))
- Feat(cli,server): full e2e via CLI — project to running URL with secrets ([3204342](https://github.com/sislelabs/kuso/commit/3204342f9534411c42d986796d19b79c2c606e4f))
- Feat(builds,ui): kuso build pipeline end-to-end (Phase A) ([b2761c1](https://github.com/sislelabs/kuso/commit/b2761c19db3fed89057c069dd90a143a0c985428))
- Feat: end-to-end install — Hetzner, ghcr images, hello-world deploy ([c9c3fa6](https://github.com/sislelabs/kuso/commit/c9c3fa6703bc73f5e748e8a4db1c7be0db99f2ca))
- Feat(cli): add agent-friendly 'kuso get' command tree ([58ab004](https://github.com/sislelabs/kuso/commit/58ab00485c060f31b68c826839037e7c8e5653d9))
- Feat(mcp): add restart_app and tail_logs tools ([4112060](https://github.com/sislelabs/kuso/commit/41120606ed926be5255c12401e5f80da1185dcbe))
- Feat(mcp): add list_apps, describe_app, troubleshoot_app ([1ce2a5d](https://github.com/sislelabs/kuso/commit/1ce2a5d435f8af00e9ad7fde5bf63f696d4bbf71))
- Feat(mcp): scaffold kuso-mcp Go module ([06826b9](https://github.com/sislelabs/kuso/commit/06826b9f5d7dbb1f2431b214a3fc344b602153c9))

### 🐛 Bug Fixes
- Fix(oauth): drop HttpOnly on JWT cookie; seed kuso-github-app from install.sh ([2709c75](https://github.com/sislelabs/kuso/commit/2709c755aa6ceaf7c59294b9ced5729926af5932))
- Fix: preview env survives PR sync + image gets promoted onto it ([cdb6c09](https://github.com/sislelabs/kuso/commit/cdb6c098d43bd4444510c5667fec14ae5ee6214d))
- Fix: build poller status patch + CLI env list/set/unset response shape ([3559c2f](https://github.com/sislelabs/kuso/commit/3559c2f826f720c9775823bd469c20f37fcb963e))
- Fix(db): cascade Audit + Token + group + GithubUserLink rows on user delete ([8088e6f](https://github.com/sislelabs/kuso/commit/8088e6f166a72a88864fa8fa39a230a3cfebf712))
- Fix(secrets): race-free single-key upsert/remove ([dfa37c9](https://github.com/sislelabs/kuso/commit/dfa37c963938a45a820945be071bdf160a5f6551))
- Fix(install.sh): create kuso namespace before applying registry ([954c0fe](https://github.com/sislelabs/kuso/commit/954c0fe8fc966ab53c1c18e04cd581c459356587))
- Fix(server,deploy): GitHub App install callback + secret wiring ([5e4bfb3](https://github.com/sislelabs/kuso/commit/5e4bfb3a7d86f2d666a93067ba5ac41fe605f494))
- Fix(addons,server): connection-secret naming + env merge-patch (Phase 7 smoke) ([375e06f](https://github.com/sislelabs/kuso/commit/375e06f717e5f3c72cd295236d0b1f84901432da))
- Fix(server): three bugs in the first-boot config path ([8080e38](https://github.com/sislelabs/kuso/commit/8080e3833876338ddb7cbe078cb0c0b446e2bc98))
- Fix(client): blank UI on first load — four bugs in one chain ([148293b](https://github.com/sislelabs/kuso/commit/148293b89709825b3e46e58d4c5d66a678ec81c4))
- Fix: complete rebrand cleanup — kuso-dev -> sislelabs, add VERSION stubs ([e310103](https://github.com/sislelabs/kuso/commit/e31010385e05856fc53bcdbe8c1796da3d454c70))

### 👷 CI
- Ci: add per-subproject GitHub Actions workflow ([76cdff3](https://github.com/sislelabs/kuso/commit/76cdff3d9bae4cc1b449b177b6190cd8eaff63ff))

### 📝 Docs
- Docs: workflow reference + live test plan for Go server cutover ([41c5eb2](https://github.com/sislelabs/kuso/commit/41c5eb2140d6a160dbcc144cf4c50d8cc9ef5fbb))
- Docs: rewrite spec for NestJS → Go server port ([d574f4f](https://github.com/sislelabs/kuso/commit/d574f4f7aedd7eb6dd29322c4ebff54ed4c18742))
- Docs: v0.2 design — projects, not pipelines (Phase 0) ([2dd5860](https://github.com/sislelabs/kuso/commit/2dd5860df48cb009901912368f6caf1f8023b7ed))
- Docs: seed PRD, REBRAND notes, and .claude/skills ([4937a24](https://github.com/sislelabs/kuso/commit/4937a249b808717f1af7000acd4b476b30066b18))

### 🔨 Refactors
- Refactor: purge v0.1 modules — apps/pipelines/deployments/repo/addons (Phase C) ([b939f06](https://github.com/sislelabs/kuso/commit/b939f06b131a935822241efe4de0b273da0ff5b9))
- Refactor: rewrite all upstream asset refs to sislelabs/kuso-* paths ([89bf4c8](https://github.com/sislelabs/kuso/commit/89bf4c8843881958108d5ae821aeb33c9f9ffab1))
- Refactor: rebrand kubero -> kuso (full pass) ([b96cc57](https://github.com/sislelabs/kuso/commit/b96cc57c82fe4a821dd569c1dce282a23cff8376))

### 🧪 Tests
- Test(operator): add CRD dry-run smoke test on kind (3b) ([d55522a](https://github.com/sislelabs/kuso/commit/d55522ad1f3ef34e55ef106e833e045ca681a163))
- Test(mcp): add stdio integration test suite (3a) ([6671f36](https://github.com/sislelabs/kuso/commit/6671f363ef39212b253c2ab069320b796f32d96f))

### 🧹 Chores
- Chore: extend finalizer sweep to KusoBuild + bump server to v0.2.0-rc10 ([196ba3a](https://github.com/sislelabs/kuso/commit/196ba3aedd45060c610f5dff657203a12be6f81e))
- Chore: close remaining gaps — finalizer sweep, runtime gate, dead CLI ([46e0906](https://github.com/sislelabs/kuso/commit/46e09064ee2388273665226094f0fa7786313591))
- Chore(deploy): drop ghcr-pull secret — kuso-server-go is public on GHCR ([9a5bfd5](https://github.com/sislelabs/kuso/commit/9a5bfd5aecb62fe5f3e375b7bd7eb32b6007da3c))
- Chore(deploy): repoint manifests at GHCR Go image + add ghcr-pull doc ([648bf33](https://github.com/sislelabs/kuso/commit/648bf338a1170182296ccc98a8c2d21000614332))
- Chore: delete TS server, repoint helm chart + CI at server-go ([98db71e](https://github.com/sislelabs/kuso/commit/98db71ea3ce7eba016ca5f1754fb1c1cbb552bf6))
- Chore: import cli from kubero-dev/kubero-cli ([3a30d23](https://github.com/sislelabs/kuso/commit/3a30d232c3273abc8c01c9ab0c0b5b23cbc432d0))
- Chore: import operator from kubero-dev/kubero-operator ([f8c47a2](https://github.com/sislelabs/kuso/commit/f8c47a202819aec20543902005818b0c6d3ecd1e))
- Chore: import server and client from kubero-dev/kubero ([8d9de15](https://github.com/sislelabs/kuso/commit/8d9de15d7e84a8f3e61691a1f97405b7e300659b))
- Chore: bootstrap kuso monorepo ([78dce62](https://github.com/sislelabs/kuso/commit/78dce62181a735bd7a2554b24c5faabaa19b2aa4))

<!-- generated by git-cliff -->
