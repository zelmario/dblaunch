# Notes on anydbver `tools/run_k8s_operator.py` (v0.1.58)

All citations are `tools/run_k8s_operator.py:LINE` unless another file is named. The script is 2,809 lines, Python 3, one `main()` at 2677.

## 0. How the script is invoked (context, outside the script)

- anydbver (Go) runs it inside its base container, not on the host: `cmd/anydbver/anydbver.go:1177-1181` runs `python3 tools/run_k8s_operator.py <args>` via `RunCommandInBaseContainerWithTimeout` with timeout `runtools.COMMAND_TIMEOUT*6`.
- Mounts (`cmd/anydbver/anydbver.go:1150-1162`): `<config>/secret` to `/vagrant/secret`, `~/.kube` to `/vagrant/secret/.kube`, `~/.config/gcloud` to `/vagrant/secret/gcloud`, `<cache>/data` to `/vagrant/data`, and only the single file `tools/run_k8s_operator.py` from a project checkout (comment: mounting all of tools/ would make the container download yq into the checkout).
- Pre-script shell in the same command (`cmd/anydbver/anydbver.go:1179`): copy kubeconfig to `/root/.kube/config`; copy gcloud config; if `/usr/local/bin/kubectl` missing, download `https://dl.k8s.io/release/$(curl -L -s https://dl.k8s.io/release/stable.txt)/bin/linux/<GOARCH>/kubectl` (unpinned, "stable"); if `/vagrant/tools/yq` missing, download `https://github.com/mikefarah/yq/releases/latest/download/yq_linux_<GOARCH>` (unpinned, "latest"); `useradd` the host uid; `mkdir -p /vagrant/data/k8s`; `git config --global http.postBuffer 524288000`; `safe.directory '*'`; for a remote cluster IP rewrite `0.0.0.0:<port>` to `<ip>:6443` in kubeconfig and `kubectl config use-context k3d-<name>` (`cmd/anydbver/anydbver.go:1164-1168`). After the script, `chown -R <uid> /vagrant/data/k8s/` and propagate the script's exit code.
- Both downloads happen only if the file is missing inside the container (`test -f ... ||`), so they are cached as long as the container survives; yq lands in `/vagrant/tools/yq`, which is container-local (tools/ is not mounted).
- On failure Go prints only lines matching `^fatal:` and exits `runtools.ANYDBVER_ANSIBLE_PROBLEM` (`cmd/anydbver/anydbver.go:1184-1193`). The Python script never prints `fatal:`, so a failing script yields no useful output in that path.
- Keyword to flag mapping lives in the `k8s_arguments` table of `anydbver_version.sql:4344-4422` (for example `k8s-minio` sends `--minio latest,helm=minio` and `--minio-certs self-signed`; `k8s-pmm` default `--pmm 2.42.0,helm=percona-helm-charts:1.3.14,certs=self-signed,namespace=monitoring`; default operator versions PG 3.1.0, PXC 1.20.0, PSMDB 1.23.1, PS 1.2.0, CNPG 1.30.1, Crunchy 6.0.2, cert-manager 1.21.2, pmm-ha 1.4.1 deps 1.0.0). Defaults like `--db-replicas 3` for PSMDB/PG/CNPG/Crunchy and `--db-shards 1` for PSMDB come from that table, not from argparse.
- Each helper (cert-manager, ingress, PMM, MinIO, loki, kube-fledged) only runs when `--operator` is empty (2775-2794, 1037-1038, 1231-1232, 2374-2375, 2770). So anydbver calls the script once per keyword: one run for infra, one run per operator.

## 1. CLI arguments (argparse, 2678-2748)

| Flag | dest | Default | Effect / where used |
|---|---|---|---|
| `--data-path` | data_path | `""` then `<repo>/data/k8s` (2756-2759) | Root for operator git clones, locks, work dirs, generated yaml. In the container this is `/vagrant/data/k8s` (mounted cache). |
| `--helm-path` | helm_path | `""` then `<repo>/data/helm` (2751-2755) | HELM_CACHE_HOME/CONFIG_HOME/DATA_HOME root (933-946). Persisted in mounted cache, so `helm repo add` state survives runs. |
| `--operator` | operator_name | `""` | Selects operator; empty means "infra only" run. |
| `--version` | operator_version | `"1.1.0"` | Operator git branch/tag and helm chart version. |
| `--operator-options` | operator_options | `""` | Never read. Dead. |
| `--db-version` | db_version | `""` | PXC image (2032-2048), PSMDB image (2145-2149), PG major or exact tag (626-633), CNPG image (2169-2173), Crunchy major or image (2194-2207), PG helm image (1870-1875). |
| `--cert-manager` | cert_manager | `""` | Version to install (non-helm 2788, helm 2777); also gates self-signed certs for MinIO/PMM (1059, 1222, 1242) and `pxc.certManager=true` in PXC helm (1830-1831) and wildcard ingress cert (2390, 2405). |
| `--cluster-domain` | cluster_domain | `"cluster.local"` | Service FQDNs everywhere; PSMDB `clusterServiceDNSSuffix` (2135-2137). |
| `--pmm` | pmm | `""` | Comma settings string parsed by `parse_settings` (1936-1991). |
| `--pmm-cpus` | pmm_cpus | `""` | PMM CPU limit (1091-1095) plus nginx worker count (1134-1135). |
| `--minio` | minio | None (`nargs='?'`) | MinIO settings string `version,opts` parsed by `soft_params` (1164-1204). |
| `--backup-type` | backup_type | `""` | `gcs` path for PG (648-652, 1746, 1750); `s3` for `enable_pgv2_s3` URL parsing (1464). |
| `--backup-url` | backup_url | `""` | External S3 `https://KEY:SECRET@host:port/bucket` (1543-1557, 1625-1631). |
| `--bucket` | bucket | `""` | Bucket override, default `operator-testing`. |
| `--s3-region` | s3_region | `"us-east-1"` | Region in Crunchy/PG/PXC/PSMDB external S3 (1536, 1656, 1665). |
| `--gcs-key` | gcs_key | `""` | File for PG GCS secret (649-650). |
| `--minio-certs` | minio_certs | `""` | `self-signed` or a dir under the repo holding `tls.key`/`tls.crt` (1216-1223). |
| `--namespace` | namespace | `""` then per operator (2764-2765, 919-930) | psmdb, pgo, pxc, cnpg, crunchy, else `default`. |
| `--cluster-name` | cluster_name | `""` | Defaults per operator (cluster1, my-cluster-name, my-db). anydbver always passes `cluster1`. |
| `--ingress` | ingress | `""` | `nginx`, `nginxinc`, `istio` (2778-2799). |
| `--ingress-port` | ingress_port | `443` (int) | Controller HTTPS port (2389, 2404). |
| `--sql` | sql_file | `""` | Local file or S3 URL to load (2499-2520). |
| `--js` | js_file | `""` | Passed to `populate_mongodb`, a no-op (2312-2313). Dead. |
| `--info-only` | info | False | Skip deploy, only print access commands (2767-2803). |
| `--smart-update` | smart_update | False | When NOT set, merges `configs/k8s/cr-smart-update.yaml` (`spec.updateStrategy: RollingUpdate`) into v1 CRs (2016-2019). Inverted naming. |
| `--standby` | standby | False | PG standby (623-625, 2103-2110). |
| `--expose` | expose | False | PXC/PSMDB/PG/Crunchy service exposure. |
| `--archive-push-async` | archive_push_async | False | Extra pgBackRest async config in `enable_pgv2_s3` (1492-1503). |
| `--cluster-tls` | cluster_tls | False | PG 1.x TLS only (634-639). |
| `--db-replicas` | db_replicas | None | Replica counts per operator. |
| `--db-shards` | db_shards | None | PSMDB: only `"0"` does anything (disables sharding, 2156-2158). |
| `--update-strategy` | update_strategy | None | PXC helm `updateStrategy` (1832-1834). |
| `--helm` | helm | False | Helm install path (`setup_operator_helm`). |
| `--helm-chart-version` | helm_chart_version | `""` | Never read (`pmm["helm_chart_version"]` is a different key). Dead. |
| `--helm-values` | helm_values | `""` | `-f` for PXC/PS/PG/PSMDB helm and pmm-ha (1828, 1851, 1892, 1915, 2657). |
| `--memory` | memory | None | PSMDB, PG 1.x, CNPG, Crunchy, PG helm 1.x limits. |
| `--storage-size` | storage_size | `""` | CNPG (2174-2176), Crunchy (2208-2212). |
| `--loki` | loki | False | Install loki-stack (2772-2773) and add a Loki datasource to PMM (1144-1152). |
| `--kube-fledged` | kube_fledged | `""` | Install kube-fledged via helm (2770-2771). |
| `--proxysql` | proxysql | False | PXC: haproxy off, proxysql on (2060-2063). |
| `--pmm-ha` | pmm_ha | `""` | pmm-ha chart version; switches to `deploy_pmm_ha` exclusively (2767-2768). |
| `--pmm-ha-deps` | pmm_ha_deps | `"1.0.0"` | pmm-ha-dependencies chart version (2618-2619). |
| `--pmm-ha-size` | pmm_ha_size | `"small"` | `small` adds `configs/k8s/pmm-ha-small.yaml` (2654-2656). |
| `--pmm-ha-replicas` | pmm_ha_replicas | `"3"` | `--set replicas=` and readyReplicas wait (2651, 2667). |
| `--pmm-ha-password` | pmm_ha_password | `"admin"` | PMM_ADMIN_PASSWORD (2603, 2639). |

Derived: `anydbver_path` = repo root (2750); `conf_path` = `<repo>/configs/k8s` (2760-2761); `args.yq` = `tools/yq` next to the script (2762, also module level 29).

### `parse_settings` for `--pmm` (1936-1991)
- First comma item is `version` (1940). `k=v` pairs, bare words become `"True"` (1941-1946).
- `helm` default `"True"` for pmm (1948-1949); `namespace` default `monitoring` (1951-1952).
- `helm=True` resolves to `percona-helm-charts` for PMM >= 2.28.0 else `perconalab` (1954-1960). `helm=<name>:<chartver>` sets `helm_chart_version` (1961-1964).
- `percona-helm-charts`: repo `https://percona.github.io/percona-helm-charts/`, name `percona`, chart `percona/pmm`, labels `app.kubernetes.io/component=pmm-server` (1966-1971). `perconalab`: repo `https://percona-charts.storage.googleapis.com/`, labels `app=monitoring,component=pmm` (1972-1976). Else the value is used as repo URL with no repo name (1977-1978), which then crashes at `pmm["helm_repo_name"]` (1070).
- `dbaas` flag (1980-1983). `certs` anything sets `certificates=self-signed` (1985-1986), so `certs=<dir>` custom certs can never work through this path (custom check at 1054-1057 requires `!= "self-signed"`).
- `password` default `verysecretpassword1^` (1988-1989).

### `soft_params` for `--minio` (1164-1204)
`opt.split(",", 1)` unpacked into two values (1166), so a value without a comma raises ValueError. anydbver always sends `latest,helm=minio`. Recognised: `name=`, `helm`/`helm=`, `dns=`, `certs`/`certs=`, `namespace=`/`ns=`, `sql=`/`s3sql=`, `backup-type=`, `backup-url=`, `bucket=`, `gcs-key=`, `standby[=]`, `proxysql[=]`. Only `certs` (1228-1229) and `dns` (1276, 1290) are used by `run_minio_server`. The version field is ignored: MinIO is pinned (164-165).

## 2. Tool bootstrap inside the script

- The script downloads no binaries. `kubectl`, `helm`, `git`, `sed`, `sh`, `bash` come from PATH (base container). yq is expected at `tools/yq` (29, 2762).
- Two yq handles: module `yq_path` (29) used by `set_yaml` and `cr_image` (48-49, 503-504); `args.yq` used by `merge_cr_yaml`, `enable_pgv2_s3`, `enable_pgbackrest_s3`, PMM chart lookup (1297-1301, 1471-1482, 1573-1585, 1106, 1111). Same path.
- Helm state dirs: `<helm_path>/{cache,config,data}` created by `mkdir -p` on every `run_helm` call (933-935). Persisted, so repos stay added; `helm repo update` is only run for jetstack (903), PMM (1072), MinIO (1254), percona in pmm-ha (2607). The operator helm path (1809-1908) never runs `helm repo update`, so a cached percona index can miss new chart versions.
- Network lookups at runtime: Docker Hub tag API (455-468, 471-484, 487-500), Crunchy registry auth/manifest (293-332), all with 30 s urllib timeouts (312, 321, 459, 476, 492).

## 3. Core helpers

### `run_fatal` / `run_get_line` (32-68)
- `Popen(stdout=PIPE, stderr=STDOUT)`, then `process.wait(timeout=600)`, then `communicate()` (35-38, 58-61). Wait before reading a PIPE can deadlock when output exceeds the pipe buffer (about 64 KiB): large `kubectl apply` or `helm install` output would block until the 600 s timeout, which raises an uncaught `TimeoutExpired`.
- `ignore_msg` regex matched against output: on match the return code is returned (or output) even when non-zero (39-40, 62-63). Non-zero without match logs output and raises `Exception` (41-44, 64-67).
- `run_get_line(keep_stderr=False)` drops stderr (55-57).
- `COMMAND_TIMEOUT = 600` (23).

### Wait loops
`K8S_TRANSIENT_ERRORS` regex (74-76): TLS handshake timeout, Unable to connect, connection refused, i/o timeout, connection reset, server unable to handle. Added to every wait loop's ignore pattern.

| Function | Command | Iterations | Sleep | Real worst case |
|---|---|---|---|---|
| `k8s_wait_for_ready` (79-90) | `kubectl wait --timeout=2s --for=condition=ready -n NS pod -l L` | timeout//2 = 300 | 2 s if call took < 1.5 s (88-89) | about 300 x (2 s + kubectl startup) = 11 to 13 min, not 600 s |
| `k8s_wait_for_certificate_ready` (93-105) | same on `certificate NAME` | 300 | 2 s | same |
| `k8s_wait_for_job_complete` (108-118) | `kubectl wait --for=condition=complete JOB` with NO `--timeout` | 300 | 2 s | kubectl default 30 s per call, so up to 2.5 h |
| `k8s_wait_for_job_complete_label` (121-131) | same with `job -l L`, no `--timeout` | 300 | 2 s | up to 2.5 h |
| `wait_for_success` (134-145) | arbitrary command | timeout//2 | 2 s | depends on inner `--timeout` |
| `k8s_check_ready` (148-153) | `kubectl wait` with no `--timeout` | 1 | none | up to 30 s |
| `wait_for_cr_ready` (688-708) | `kubectl wait --timeout=5s --for=jsonpath={.status.state}=ready KIND/NAME` | timeout*2//5 /2 = 240 (timeout default 1200, 701) | 2 s | about 1200 s; on timeout only logs a WARNING and returns (706-708), never fails |

Return value False is checked and raised by most callers, except `kubectl_run_curl` (1317) which ignores it.

### `branch_name` (156-161)
`latest` to `main`; `main`, `v*`, versions without a dot, or not starting with a digit stay; else prefix `v` (`1.20.0` to `v1.20.0`).

## 4. Operator source checkout (192-257)

- Git URL: `https://github.com/percona/<operator>.git`, except CNPG `cloudnative-pg/cloudnative-pg` and Crunchy `CrunchyData/postgres-operator` (180-189).
- Checkout dir `<data_path>/<operator_name>` (197).
- First time: if version contains a dot, `git clone --depth 1 -b <branch> <url> <operator>` (203-206); else full `git clone` then `git checkout <branch>` (207-212). A non-git dir of that name is deleted first (198-201).
- Cached repo (every later run, 213-231): `git fetch --depth=N` for N = 100, 200, ..., 1900 (19 fetches, 215-218), then `git fetch --unshallow` (219-221), `git fetch --tags --force --all` (226-227), `git reset --hard` (228-229), `git checkout <branch>` (230-231). So a cached checkout always becomes a full clone and costs 21 network round trips per run. Major speed cost; the shallow clone on first run is undone on the second.
- `prepare_operator_checkout` (234-257): exclusive `fcntl.flock` on `<data_path>/.<operator>.lock` (246-248) around the git update, then `copytree` without `.git` to `<data_path>/work/<namespace>-<pid>/<operator>` (250-254); removed at exit via `atexit` (255); `chdir` there (256). Returns the work dir, which becomes `args.data_path` (2007-2008). All later `./deploy/...` paths are relative to the private copy. Parallel deploys of the same operator serialize on the lock for the whole git update.

## 5. Main flow (2677-2805)

1. Parse args, derive paths, namespace default (2748-2765).
2. If `--pmm-ha` and not `--info-only`: `deploy_pmm_ha` only (2767-2768).
3. Else, not info: kube-fledged (only without operator, 2770-2771); loki (2772-2773, itself returns when an operator is set, 2374-2375).
4. `--helm`: cert-manager by helm, ingress (nginxinc, nginx, istio order), then `setup_operator_helm` (2774-2784). Non-helm: cert-manager by manifest, ingress (nginx, nginxinc, istio order), then `setup_operator` (2785-2795). Note in helm mode `setup_operator` is never called, so PMM and MinIO servers are not installed by a `--helm` run (they live in `setup_operator` 1997-2002).
5. Ingress resources for PMM/MinIO if ingress is nginx or nginxinc (2796-2799). This runs on operator runs too.
6. `--sql`: `populate_db` (2800-2801).
7. Always `operator_info` (2803), then log `Success` (2805). Exit code 0; any exception gives Python's traceback and exit 1.

`setup_operator` (1994-2278) order: PMM server (1997-1999), MinIO server (2001-2002), return if no operator (2004-2005), checkout (2007-2008), stage CNPG/Crunchy files (2011-2015), smart-update merge (2016-2019), wait kube-dns ready (2021-2022), create namespace ignoring AlreadyExists (2023-2024), per-operator CR edits (2026-2228), PMM/MinIO/S3 wiring (2230-2262), apply and wait (2264-2278).

## 6. cert-manager

- Manifest mode `run_cert_manager` (853-864): `kubectl apply --server-side=true -f https://github.com/cert-manager/cert-manager/releases/download/v<ver>/cert-manager.crds.yaml`, then `.../cert-manager.yaml` (854-857). Waits ready for labels `app.kubernetes.io/name=cert-manager`, `=webhook`, `=cainjector` in ns `cert-manager` (858-863). Then `wait_for_cert_manager_webhook` (867-888): up to 12 attempts, 10 s apart: delete pod `cert-manager-webook-test` (typo kept, 873), `kubectl run -i --rm --restart=Never cert-manager-webook-test --image=curlimages/curl -- curl -ks https://cert-manager-webhook.cert-manager.svc:443/mutate`, success when output matches `Bad Request|resource list for metrics.k8s.io` (876-880). Note the ignore match makes success; a non-zero exit without match raises and retries. Worst case about 2 min of sleeps plus 12 pod starts.
- Helm mode `run_cert_manager_helm` (900-916): repo `jetstack` `https://charts.jetstack.io`, `helm repo update jetstack`, `helm install cert-manager jetstack/cert-manager --namespace cert-manager --create-namespace --version <ver> --set installCRDs=true` (905-910). Note `--version` is passed without `v`. Same three waits, no webhook probe.
- `cert_manager_ver_compat` (842-850) downgrades to 1.5.5 for PSMDB < 1.12.0 but every call is commented out (2776, 2787). Dead.

## 7. Self-signed certificate helpers

- `gen_self_signed_cert` (987-1016): writes `<data_path>/<cert_name>.yaml` with an `Issuer selfsigning-issuer` (selfSigned) and `Certificate <svc>-tls`, secret `<svc>-tls`, CN `<fqdn>`, dnsNames `<fqdn>` and `<svc>.<ns>.svc.<domain>`; `kubectl --namespace NS apply` (1015-1016).
- `gen_wildcard_ns_self_signed_cert` (949-984): Issuer plus Certificate `ingress-default-tls`, CN `<ns>.svc.<domain>`, dnsNames `<ns>.svc.<domain>`, `*.<ns>.svc.<domain>`, `*.<domain>`; applied with no namespace flag (983), so it lands in the current context namespace.

## 8. k8s-minio (`run_minio_server`, 1226-1294; `minio_tls_enabled`, 1207-1223)

- Runs only without `--operator` (1231-1232).
- TLS on when cert-manager set and `minio_certs == self-signed`, or custom certs dir with both `tls.key` and `tls.crt` under the repo (1216-1223).
- Self-signed: `gen_self_signed_cert(fqdn "s3.<domain>", ns default, svc minio-service, file minio-certs)` then wait certificate `minio-service-tls` ready (1242-1245). Custom: `kubectl create secret tls minio-service-tls --key --cert`, ignoring "already exists" (1246-1250).
- Helm: repo `minio-stable` `https://charts.min.io/`, `helm repo update minio-stable` (1252-1255). Install (1258-1274): release `minio-service`, chart `minio-stable/minio --version 5.4.0` (165), `image.repository=pgsty/minio`, `image.tag=RELEASE.2026-08-04T00-00-00Z` (164), `mcImage.repository=pgsty/mc` same tag (comment 1256-1257: quay.io/minio answers 401), `mode=standalone`, `rootUser=REPLACE-WITH-AWS-ACCESS-KEY`, `rootPassword=REPLACE-WITH-AWS-SECRET-KEY`, `service.type=ClusterIP`, `persistence.size=2Gi`, bucket `operator-testing` policy none purge false, requests 256Mi / 100m. Namespace: default (no `--namespace`).
- With `--ingress` and `dns=`: `ingress.enabled=true`, class, `ingress.tls=true`, `ingress.hostname` (1276-1282).
- TLS: `tls.enabled=true`, `tls.certSecret=minio-service-tls`, `tls.publicCrt=tls.crt`, `tls.privateKey=tls.key`, `service.port=443` (1283-1289); for nginx ingress with dns, annotate `ing/minio-service nginx.org/ssl-services=minio-service` (1290-1292).
- No wait for MinIO readiness at all; `helm install` without `--wait`. Re-install errors "cannot re-use a name" are ignored (946), so reruns are idempotent but never upgrade.
- Endpoints the operators use: `http://minio-service.default.svc.<domain>:9000` or `https://...:443`.

## 9. k8s-pmm (`run_pmm_server`, 1036-1161)

- Runs only without `--operator` (1037-1038).
- Creates namespace `pmm["namespace"]` ignoring AlreadyExists (1048-1050).
- Certificates: cert-manager plus `certificates == self-signed` uses `gen_self_signed_cert("pmm.<domain>", ns, "monitoring-service", "pmm-certs")` (1059-1061); custom certs create secret `monitoring-service-tls` in the current namespace, not the PMM namespace, with the MinIO error message (1062-1066).
- Idempotency check: `k8s_check_ready(ns, "app=monitoring,component=pmm")` returns early if ready (1068-1069). Those are the perconalab labels; the percona chart uses `app.kubernetes.io/component=pmm-server`, so for PMM >= 2.28 the check never matches and costs up to 30 s (no `--timeout`), then `helm install` hits "cannot re-use a name" which is ignored.
- Helm repo add plus update for the chosen repo (1070-1073).
- percona chart: `helm install monitoring percona/pmm --set secret.pmm_password=<pw> --set service.type=ClusterIP --set image.tag=<version>` (1076-1080). perconalab: `helm install monitoring perconalab/pmm-server --set credentials.username=admin --set credentials.password=<pw> --set service.type=ClusterIP --set imageTag=<version> --set platform=kubernetes` (1082-1086).
- `cpus=`: `--set-string pmmResources.limits.cpu=<n>` on percona chart only; else prints a warning with `print` (1091-1095).
- Chart version: from `helm=...:<chartver>`, else for percona: `helm search repo percona/pmm --versions -o yaml | yq '[.[] | sort_keys(.app_version) | select(.app_version == "<ver>")][0].version'` (1104-1107); PMM 2.27.0 pinned to chart 2.26.1 (1108-1109); else perconalab search on `<major.minor>.*` (1110-1112). `sort_keys(.app_version)` sorts map keys, not the list; it just picks the first match.
- `--namespace <ns>` (1117-1122), `dbaas` adds `pmmEnv.ENABLE_DBAAS=1` and `pmmEnv.ENABLE_BACKUP_MANAGEMENT=1` (1124-1128).
- Wait ready for `pmm["labels"]` (1132-1133). With cpus on percona chart, `limit_pmm_nginx_workers` (1019-1033): `kubectl exec <pod> -- bash -c "sed -i 's/^worker_processes auto;/worker_processes N;/' /etc/nginx/nginx.conf && nginx -s reload"`, N = ceil(cpus). Lost on pod restart (comment 1023).
- perconalab only: `time.sleep(10)` then `kubectl exec -it monitoring-0 -- grafana-cli ... admin reset-admin-password "$ADMIN_PASSWORD"` (1136-1141).
- Loki datasource: `kubectl run -i --rm loki-pmm-setup --image=curlimages/curl -- curl -i http://admin:<pw>@monitoring-service.<ns>.svc.cluster.local/graph/api/datasources -X POST ...` with URL `http://loki-stack.loki-stack.svc.cluster.local:3100` (1144-1152). Hardcodes `cluster.local`. But `run_pmm_server` only runs without `--operator`, and `setup_loki` too, so both must be in the same infra run.
- DBaaS registration is entirely commented out (1153-1161); only logs "Added DBaaS to PMM: " with an empty message.

### PMM wiring into operators (`enable_pmm`, 1367-1452)
- Merges a CR fragment via `merge_cr_yaml` (1392-1393): `spec.pmm.enabled=true`, `serverHost=monitoring-service.<pmmns>.svc.<domain>`, plus `serverUser: admin` except PSMDB >= 1.13.0 and PG >= 2.2.0 (1376-1388).
- Secrets written and applied in the cluster namespace (1445-1449):
  - PXC: Secret `<users_secret>` with hardcoded base64 passwords for clustercheck, monitor, operator, proxyadmin, replication, root, xtrabackup, and `pmmserver=<b64 pw>` (1396-1411). This pre-creates the users secret so every deploy gets the same fixed passwords.
  - PG: Secret `<cluster>-pmm-secret` with `password` and `username=admin` (1413-1423).
  - PSMDB: Secret `<users_secret>` with fixed backup, clusterAdmin, clusterMonitor, userAdmin users and passwords plus `PMM_SERVER_USER=admin` and `PMM_SERVER_PASSWORD` (1425-1442).
  - PS (percona-server-mysql-operator): returns early (1443-1444), so only the CR fragment is merged, no secret.
- PG >= 2.2.0: `create_pmm_api_key` (1450-1452, 1327-1364): loops forever while the response is empty, with no sleep and no cap (1352-1357). Each loop: `kubectl -n <ns> create job create-pmm-api-key-<cluster> --image=curlimages/curl -- curl -s http://admin:<pw>@monitoring-service.<pmmns>.svc.<domain>/graph/api/auth/keys -X POST -d '{"name":"<secret name stripped>","role":"Admin"}'`, wait complete (ignores failure), read logs, delete job (1311-1324). Then base64 the `key` and `kubectl patch secret/<cluster>-pmm-secret` item `PMM_SERVER_KEY` (1358-1364). Grafana API keys are PMM 2 only; on PMM 3 the response is a JSON error and `json.loads(resp)["key"]` raises KeyError.
- PSMDB helm path: `create_pmm_api_key(args, "<cluster>-secrets", "PMM_SERVER_API_KEY")` then `kubectl patch psmdb --type=merge` enabling PMM (1922-1933).
- `enable_pmm` uses `StrictVersion(args.operator_version)` (1376, 1450): crashes with `main` or any non-numeric version.

## 10. k8s-pmm-ha (`deploy_pmm_ha`, 2592-2674)

- Wait kube-dns (2596-2597). Namespace: `args.namespace` unless empty or `default`, else `pmm` (2599). anydbver passes `--namespace pmm` (`anydbver_version.sql:4372`).
- Repo `percona` add plus update (2605-2608); create namespace (2610-2611).
- `helm upgrade --install pmm-operators percona/pmm-ha-dependencies --namespace ns --create-namespace --timeout 600s [--version deps]` (2615-2620).
- Wait every Deployment Available: `kubectl wait --for=condition=Available --timeout=5s -n ns deployment --all`, timeout 600 so 300 iterations of about 5 s (2625-2631) = up to 25 min.
- Secret `pmm-secret` with `PMM_ADMIN_PASSWORD`, `PMM_CLICKHOUSE_USER=clickhouse_pmm`, random `PMM_CLICKHOUSE_PASSWORD`, `VMAGENT_remoteWrite_basicAuth_username=victoriametrics_pmm` and random password, random `PG_PASSWORD`, `GF_PASSWORD` (`secrets.token_urlsafe(18)`), "already exists" ignored (2637-2646).
- `helm upgrade --install pmm-ha percona/pmm-ha --namespace ns --timeout 600s --set replicas=N [--version] [-f configs/k8s/pmm-ha-small.yaml] [-f helm_values]` (2649-2659).
- Wait `sts/pmm-ha` `{.status.readyReplicas}=N` with `--timeout=2s`, timeout 1800 so 900 iterations (2665-2672).
- Prints port-forward instructions (2574-2589). The Go side starts a host port-forward afterwards (`cmd/anydbver/anydbver.go:1195-1200`).

## 11. percona-xtradb-cluster-operator (non-helm, 2026-2081, applied by `run_percona_operator` 783-794)

- Cluster name default `cluster1`; otherwise `sed s/: cluster1\>/: <name>/` on `deploy/cr.yaml` (2027-2031). This rewrites every `: cluster1` value, not just metadata.name.
- `--db-version`: digits get `percona/percona-xtradb-cluster:` prefix, set `.spec.pxc.image` (2032-2036). If server major differs from the CR's `percona-xtrabackup:<maj>` image, look up newest Docker Hub tag `percona/percona-xtrabackup` matching `<maj>.N-N[.N]` (only first 100 tags by last_updated) and set `.spec.backup.image` (2037-2048, 487-500).
- `--db-replicas`: `.spec.pxc.size`, `.spec.haproxy.size`, `.spec.proxysql.size` = n; below 3 sets `.spec.unsafeFlags.pxcSize=true` and `.proxySize=true` (2049-2055).
- `users_secret` = `my-cluster-secrets` for numeric version < 1.11.0, else `<cluster>-secrets` (2056-2059).
- `--proxysql`: `.spec.haproxy.enabled=false,.spec.proxysql.enabled=true` (2060-2063). Uses a comma, which in yq is a multiple-output expression rather than `|`, so with `-i` the result depends on yq semantics; looks like a latent bug.
- `--expose`: `.spec.pxc.expose.enabled=true`, `.spec.pxc.expose.type="NodePort"` (2064-2067).
- Always `imagePullPolicy=IfNotPresent` for pxc and haproxy (2069-2070).
- >= 1.14.0: initContainer requests 100M/100m, limits 200M/200m (2072-2081, issue #18).
- Smart update merge for v1 CRs unless `--smart-update` (2016-2019).
- Backups to MinIO (`enable_minio`, 1689-1721): Secret `my-cluster-name-backup-s3` with base64 of `REPLACE-WITH-AWS-ACCESS-KEY` / `REPLACE-WITH-AWS-SECRET-KEY` (1705-1719); merged storage `spec.backup.storages.minio`: `verifyTLS: false`, `type: s3`, bucket, region `us-east-1`, `credentialsSecret: my-cluster-name-backup-s3`, endpoint `<proto>://minio-service.default.svc.<domain>:<port>` (1690-1702). proto/port is `https`/443 whenever `--minio-certs` is non-empty, else `http`/9000 (1680-1688). No backup schedule.
- External S3 (`enable_external_s3`, 1616-1671): Secret `<cluster>-backup-s3-anydbver` with AWS keys from the URL (1632-1650); storage `s3` with `verifyTLS=false`, bucket, region, credentialsSecret, endpointUrl (1652-1660). Plain http allowed (1620).
- Apply: `kubectl apply --server-side=true --force-conflicts -n ns -f ./deploy/bundle.yaml`, ignoring `status.storedVersions[..]: Invalid value` (786-787). Wait operator pods `app.kubernetes.io/name=percona-xtradb-cluster-operator` (version > 1.6.0 or non-numeric) else `name=percona-xtradb-cluster-operator` (735-746). `kubectl apply -n ns -f ./deploy/cr.yaml` (client-side, 790-791). Wait `app.kubernetes.io/instance=<cluster>,app.kubernetes.io/component=pxc` pods ready (757-758), then `wait_for_cr_ready` on `perconaxtradbcluster/<cluster>` status.state=ready (794).
- Helm mode (1804-1840): `helm repo add percona https://percona.github.io/percona-helm-charts/`; `helm install my-operator percona/pxc-operator --version <ver> --namespace ns`; wait operator; for 1.11.0 patch container name (1818-1821); wait again; `helm install <name> percona/pxc-db --version <ver> --namespace ns [-f values] [--set pxc.certManager=true] [--set updateStrategy=]`; cluster name becomes `<name>-pxc-db`, users secret = that name; wait pxc pods. No `wait_for_cr_ready` in helm mode.

## 12. percona-server-mongodb-operator (non-helm, 2127-2158)

- Cluster name default `my-cluster-name`; else `sed s/: my-cluster-name\>/: <name>/` (2128-2132). anydbver always passes `cluster1`, so the sed always runs.
- `users_secret` = `<cluster>-secrets` (2133).
- `clusterServiceDNSSuffix="svc.<domain>"` whenever cluster_domain is non-empty, so always (2135-2137).
- `--expose`: `.spec.replsets[0].expose.enabled=true` and `expose.type="NodePort"` (>= 1.18.0 or main) else `expose.exposeType` (2138-2144). `StrictVersion` crashes on non-numeric versions other than `main`.
- `--db-version`: digits get `percona/percona-server-mongodb:` prefix, `.spec.image` (2145-2149). No backup (PBM) image adjustment.
- `--memory`: rs0 and mongos memory limits (2150-2152).
- `--db-replicas`: only `"1"` acts: `.spec.replsets[0].size=1`, `.spec.unsafeFlags.replsetSize=true` (2153-2155). Any other value (5, 7) is ignored; size stays the CR default (3).
- `--db-shards`: only `"0"` acts: `.spec.sharding.enabled=false` (2156-2158). Otherwise the upstream CR sharding setting is kept (cfg plus mongos as in the example CR); shard count is never changed.
- MinIO (`enable_minio`, 1722-1745): `kubectl apply -n ns -f ./deploy/backup-s3.yaml` (operator's own example secret `my-cluster-name-backup-s3`), merge `spec.backup.enabled=true`, storage `minio` type s3, bucket, region `us-east-1`, credentialsSecret `my-cluster-name-backup-s3`, endpoint as PXC, `insecureSkipTLSVerify: true`, `prefix: ""`, plus `spec.backup.pitr.enabled: true` (1723-1739).
- External S3: secret `<cluster>-backup-s3-anydbver`, storage `s3` with `insecureSkipTLSVerify=true`, `prefix=""`, `backup.enabled=true` (1661-1671). No PITR in this path.
- Apply and wait like PXC: operator label `name=percona-server-mongodb-operator` (746), cluster label `app.kubernetes.io/instance=<cluster>,app.kubernetes.io/component=mongod` (761-762), then `perconaservermongodb` status ready.
- Helm mode (1903-1933): `helm install my-operator percona/psmdb-operator --version --namespace --create-namespace --timeout 600s`; wait `app.kubernetes.io/name=psmdb-operator`; `helm install <name> percona/psmdb-db ... --version <operator version> [-f]`; name becomes `<name>-psmdb-db`; wait `app.kubernetes.io/instance=<name>`; PMM API key plus `kubectl patch psmdb`. Note `create_pmm_api_key` is called before checking `args.pmm` but returns when pmm is empty (1328).

## 13. percona-server-mysql-operator (2083-2094)

- Name default `cluster1`, set `.metadata.name` with yq (2086-2088), not sed (0.12 renamed the example to ps-cluster1).
- `--db-replicas`: `.spec.mysql.size`, `.spec.proxy.haproxy.size`; below 3 adds `unsafeFlags.mysqlSize` and `proxySize` (2089-2094).
- No db-version, expose, memory, backup or MinIO handling. `enable_minio` has no PS branch; `enable_external_s3` warns "not supported" (2261-2262). PMM: only CR fragment merge (no secret, 1443-1444).
- Excluded from smart-update merge (2016).
- Apply and wait: operator label `app.kubernetes.io/name=percona-server-mysql-operator` (741-742), cluster label `statefulset.kubernetes.io/pod-name=<cluster>-mysql-0` (759-760), CR kind `perconaservermysql` ready.
- Helm mode (1841-1857): `percona/ps-operator --version`, cluster name forced to `my-db` regardless of `--cluster-name` (1846), `helm install my-db percona/ps-db` with no `--version` (1849-1850), name `my-db-ps-db`, wait with 1200 s timeout (1856).
- `populate_db` and `operator_info` have no PS branch (2509-2520, 2561-2571).

## 14. percona-postgresql-operator (2096-2125, `run_pg_operator` 615-676)

CR edits in `setup_operator`:
- `users_secret = cluster_name + "-users"` computed before the default name is applied (2097-2099), so an empty name gives `-users`.
- Name default `cluster1`, else sed (2098-2102).
- Standby: 1.x sed `standby: false` to true (2103-2105, `.format` is a no-op); 2.x+ `.spec.standby.enabled=true`, `.spec.standby.repoName="repo1"` with message "enable minio backups" (2106-2110). No standby host or source cluster wiring here.
- 1.x memory limits (2112-2114). Expose: 1.x primary, replicas, pgBouncer LoadBalancer (2115-2119); 2.x+ `.spec.expose.type="LoadBalancer"`, `.spec.proxy.pgBouncer.expose.type="NodePort"` (2120-2125).

`run_pg_operator`:
- 1.x, 2.0.x, 2.1.x: sed `namespace: pgo` to ns in `deploy/operator.yaml` (616-620). Always in `cr.yaml` (621-622). Standby sed again (623-625).
- `--db-version` (626-633) via `set_pg_major_in_images` (528-612):
  - Exact tag (contains a dot): only if CR uses `percona-distribution-postgresql`; checks Docker Hub tag exists; sets `.spec.image="docker.io/percona/percona-distribution-postgresql:<tag>"`, leaves pgBackRest (546-563).
  - Major with `e2e-tests/release_versions` pins (`IMAGE_POSTGRESQL<maj>`, `IMAGE_BACKREST<maj>`, `IMAGE_PGBOUNCER<maj>`) and `pgv2.percona.com` CR: set `.spec.image`, `.spec.backups.pgbackrest.image`, `.spec.proxy.pgBouncer.image` (507-525, 565-577).
  - 3.x without pins: newest `percona-distribution-postgresql` tag for the major from the first 100 Docker Hub tags, sed into cr.yaml (579-591, 446-468).
  - 2.x: regex `ppg<ver>-(postgres-gis|postgres|pgbouncer|pgbackrest)` retag to `ppg<major>-...`, after checking each tag exists on Docker Hub (593-612).
  - On success `.spec.postgresVersion=<major>` (631-633); on any failure images and postgresVersion stay as shipped.
- `--cluster-tls` on 1.x only: yq with `.+opspec.sslCA` (636), an apparent typo for `.spec.sslCA` (634-639).
- Replicas: 1.x `.spec.pgReplicas.hotStandby.size` (641-643); >= 2.0.0 `.spec.instances[0].replicas` (644-646).
- GCS: secret `<cluster>-backrest-repo-config --from-file=gcs-key=<file>`, `.spec.backup.storages["my-gcs"]` type gcs (648-652). That is the 1.x schema; no 2.x GCS support.
- v2 CR (`.percona.com/v2` in cr.yaml): env `PGO_NAMESPACE`, `PGO_TARGET_NAMESPACE`; `kubectl apply --server-side=true --force-conflicts -n ns -f ./deploy/bundle.yaml`, ignore "already exists" (653-658). Wait operator label `pgv2.percona.com/control-plane=postgres-operator` for main or > 2.1.0, else `pg.percona.com/control-plane=postgres-operator` (659-663). `StrictVersion(op_ver)` crashes for non-numeric versions other than `main`.
- v1: `kubectl apply -f ./deploy/operator.yaml`, wait `name=postgres-operator`, then `time.sleep(30)` (664-669).
- `kubectl apply -n ns -f ./deploy/cr.yaml`; wait cluster label: >= 2.6.0 `postgres-operator.crunchydata.com/cluster=<c>,...role=primary`, 2.0 to 2.5 `role=master`, else `name=<c>` (671-674, 763-773). >= 2.0.0 `wait_for_cr_ready` on `perconapgcluster` (675-676).

MinIO / S3 for PG:
- v2 CR with MinIO (`enable_minio` 1746-1749 to `enable_pgv2_s3` 1455-1516): yq deletes `repos[0].volume`, sets `configuration[0].secret.name=<c>-pgbackrest-secrets`, `repos[0].name=repo1`, `s3.bucket`, `s3.region=us-east-1`, `s3.endpoint=https://minio-service.default.svc.<domain>:443` (always https/443, even when MinIO has no TLS). Secret `<c>-pgbackrest-secrets` with `s3.conf`: `repo1-s3-key`, `repo1-s3-key-secret`, `repo1-storage-verify-tls=n`, `repo1-s3-uri-style=path`; `--archive-push-async` adds `archive-async=y`, `spool-path=/pgdata`, archive-get process-max 2, archive-push process-max 4 (1485-1516). If `--backup-type s3` with URL, host/port/user/pass come from the URL; port may be None, giving `:None`.
- v1 CR with MinIO (1750-1794): needs `--minio-certs`, else warn and return. Secret `<c>-backrest-repo-config` with `aws-s3-key`, `aws-s3-key-secret` (placeholder keys), storage `minio` with `endpointUrl: minio-service.default.svc.<domain>`, `uriStyle: path`, `verifyTLS: false`, plus schedule `sat-night-backup` `0 0 * * 6` keep 3 full.
- External S3 (`--backup-url` without MinIO): >= 2.0.0 uses `enable_pgbackrest_s3` (1519-1613), https only (raises otherwise, 1546-1549), bucket from path, region from `--s3-region`; 1.x warns and ignores (2254-2258).
- `--minio` takes precedence over `--backup-url` (2251-2253).
- Helm mode (1858-1902): `percona/pg-operator --version --create-namespace --timeout 600s`, operator label via `op_labels("postgres-operator")`; `helm install <name> percona/pg-db --timeout 600s --version`; `db-version` starting with `ppg` sets `image.pgver`, else `pgPrimary.image` (1.x keys); replicas `replicas.size`; 1.x memory keys; name becomes `<name>-pg-db`; wait `name=` or (>2.1.99) `app.kubernetes.io/component=pg,app.kubernetes.io/instance=`.

## 15. cloudnative-pg-operator (CNPG)

- Repo `github.com/cloudnative-pg/cloudnative-pg` (181). Bundle: `releases/cnpg-<version>.yaml`, or newest `cnpg-*.yaml` by string sort for branches (260-274). String sort means `cnpg-1.9.x` sorts after `cnpg-1.30.x`.
- CR: copy `docs/src/samples/cluster-example.yaml` to `deploy/cr.yaml` (277-290).
- Edits (2160-2182): name default `cluster1` via sed `: cluster-example` (2161-2164); users_secret `<c>-superuser`; `.spec.instances`; `.spec.imageName` (digits prefixed `ghcr.io/cloudnative-pg/postgresql:`); `.spec.storage.size`; memory limit and request; always `.spec.enableSuperuserAccess=true`.
- PMM ignored with warning; MinIO deployed but not wired (2230-2238). `--backup-url` ignored silently (the `else` branch at 2248 is skipped for CNPG).
- Apply: bundle server-side to ns `cnpg-system` (802-804), operator label `app.kubernetes.io/name=cloudnative-pg` (725-726), CR apply, wait primary label `cnpg.io/cluster=<c>,cnpg.io/instanceRole=primary` (750-751), then `kubectl wait --timeout=5s --for=jsonpath={.status.readyInstances}=<n> cluster.postgresql.cnpg.io/<c>`, timeout 600 so up to 300 x 5 s (808-816). Default instances 3 (2266). No CR status wait (not in `PERCONA_CR_KINDS`, 691-693).

## 16. crunchy-postgres-operator (PGO)

- Repo `github.com/CrunchyData/postgres-operator` (182). Operator always in ns `postgres-operator` (172), created ignoring AlreadyExists (823-825).
- Bundle: `kubectl kustomize config/default > deploy/bundle.yaml` (348-358). Image tag rewrite: regex `<prefix>-<ver>-<build>` on `postgres-operator:` image; numeric version gives `<dist>-<version>-<build>` (362-373). Checks the Crunchy registry (`registry.developers.crunchydata.com`, anonymous token from `registry-auth.developers.crunchydata.com/auth`, HEAD manifest, UA `anydbver/registry-check`, 30 s timeouts, 293-332). Unpublished: fall back to shipped tag, else raise for numeric versions, else warn (374-393).
- CR: copy `examples/postgrescluster/postgrescluster.yaml` (415-429).
- Edits (2184-2228): name default `cluster1` via sed `: hippo`; users_secret `<c>-pguser-<c>`; `.spec.instances[0].replicas`; db-version digits: must be in `RELATED_IMAGE_POSTGRES_<n>` of the bundle (403-412) else raise, sets `.spec.postgresVersion`; non-digits set `.spec.image`; storage for instance and every pgbackrest repo volume; memory; expose: `.spec.service.type=LoadBalancer`, `replicaService` and `pgBouncer.service` NodePort (2216-2228).
- PMM ignored with warning (2243-2245). MinIO or `--backup-url`: `enable_pgbackrest_s3` (2246-2247): MinIO requires TLS (`minio_tls_enabled`), else warning and local volume backups only (1558-1565); endpoint `https://minio-service.default.svc.<domain>:443`.
- Apply: server-side bundle into `postgres-operator`, wait `postgres-operator.crunchydata.com/control-plane=postgres-operator` (728-729), CR apply, wait `...cluster=<c>,...role=master` (752-756), then `--for=jsonpath={.status.instances[0].readyReplicas}=<n>` with 5 s inner timeout, 300 iterations (831-839). Default instances passed is 1 (2270) though anydbver passes `--db-replicas 3`.

## 17. Other helpers

- **kube-fledged** (891-897): `kubectl create namespace kube-fledged` (not idempotent, raises on rerun), repo `kubefledged-charts` `https://senthilrch.github.io/kubefledged-charts/`, `helm install kube-fledged -n kube-fledged --wait kubefledged-charts/kube-fledged`.
- **loki** (2373-2379): repo `grafana` `https://grafana.github.io/helm-charts`, `helm install loki-stack grafana/loki-stack --create-namespace --namespace loki-stack --set promtail.enabled=true,loki.persistence.enabled=true,loki.persistence.size=1Gi`. No wait.
- **ingress nginx** (2398-2410): repo `ingress-nginx` `https://kubernetes.github.io/ingress-nginx`, `helm install nginx-ingress ingress-nginx/ingress-nginx --create-namespace --namespace ingress-nginx --set controller.service.ports.https=<port>`; with cert-manager adds wildcard cert and `controller.wildcardTLS.secret` / `controller.defaultTLS.secret=default/ingress-default-tls` (those keys belong to the nginxinc chart, not ingress-nginx).
- **ingress nginxinc** (2382-2395): repo `nginx-stable` `https://helm.nginx.com/stable`, chart `nginx-stable/nginx-ingress`, `controller.enableTLSPassthrough=true`, `controller.service.httpsPort.port`.
- **istio** (2413-2421): repo `istio` `https://istio-release.storage.googleapis.com/charts`; `istio-base` (istio/base), `istiod --wait`, `istio-ingress` (istio/gateway) `--wait` in `istio-system`. No Ingress resources created for istio (2796-2799).
- **Ingress resources** (2424-2496): for PMM (if pmm dict has namespace) and MinIO (if `--minio`), writes `<data_path>/ingress-<svc>.yaml`: Ingress `ingress-<svc>` in svc ns, annotation `nginx.org/ssl-services`, TLS host `<svc>.<ns>.svc.<domain>` plus optional `dns=` host, backend port 443, secret `<svc>-tls`, `ingressClassName: nginx` always (even for nginxinc). Annotations use nginx.org (nginxinc) names.
- **Everest, sharding topology beyond on/off, standby cross-cluster wiring**: not in this script. No `everest` string at all; Go handles Everest separately (`cmd/anydbver/anydbver.go:1195-1200` comment mentions it).

## 18. Load SQL and info output

- `populate_db` (2499-2520): non-file `--sql` is downloaded with `tools/download_file_from_s3.sh <url> > <data_path>/data.sql` (2500-2507). Since `tools/` is not mounted (only the .py file is, `cmd/anydbver/anydbver.go:1157-1162`) and data_path is the work dir removed at exit, the helper script path must exist in the container image.
- PG (2316-2329): waits job `backrest-backup-<c>` (1.x) or label `postgres-operator.crunchydata.com/pgbackrest-backup=replica-create` (2.x) with no inner timeout; then hardcodes `cluster1` and label `name=cluster1` (1.x label). On 2.x no pod matches, so the SQL is silently never loaded.
- Crunchy (2332-2340): `kubectl exec -i <pod> -c database -- psql -U postgres < file` on leader pods. CNPG (2343-2348): primary pod. PXC (2351-2370): waits pxc-2 (1200 s) and pxc-0, reads root password from `<c>-secrets` (helm: `<c>`), `mysql -uroot -p<pw> < file`. PSMDB: no-op (2312-2313). PS: not handled.
- `operator_info` (2560-2571): CNPG prints rw/ro services and secret commands (2523-2535); Crunchy prints services, pguser secret, psql, `pgbackrest info --stanza=db` (2538-2557); PSMDB prints `mongo` shell commands for clusterAdmin and userAdmin from `<c>-secrets` (2298-2309; `mongo` binary is gone from PSMDB 6.0+ images, should be `mongosh`); PG uses `name=<c>` and `name=<c>-replica` labels (1.x only, 436-442), so prints only the `get` line on 2.x/3.x; PXC prints `mysql -uroot -p<pw>` with the password in clear (2286-2295). PS prints nothing. Info runs after every deploy (2803), including infra-only runs, where operator_name is empty and nothing prints.

## 19. Every sleep and timeout

| Where | Value |
|---|---|
| `COMMAND_TIMEOUT` per subprocess (23, 37, 61) | 600 s, then uncaught TimeoutExpired |
| Wait loops idle sleep (89, 104, 117, 130, 144) | 2 s when a call returned in < 1.5 s |
| `kubectl wait --timeout` in loops | 2 s (84, 98, 2666), 5 s (696, 809, 832, 2626), none (113, 126, 149) |
| `wait_for_cr_ready` (688) | 1200 s nominal, 240 x 5 s; only warns |
| CNPG readyInstances (815), Crunchy readyReplicas (838), pmm-ha deps (2630) | 300 x 5 s, about 25 min |
| pmm-ha sts (2671) | 900 iterations x 2 s, about 30 min plus overhead |
| PS helm cluster wait (1856), PXC node2 wait (2360) | 2 x 600 = 600 iterations |
| cert-manager webhook (867, 888) | 12 attempts, 10 s sleep |
| PG 1.x after operator ready (669) | `time.sleep(30)` |
| perconalab PMM before password reset (1137) | `time.sleep(10)` |
| helm `--timeout` (1863, 1869, 1908, 1914, 2617, 2650) | 600s |
| urllib registry/hub (312, 321, 459, 476, 492) | 30 s each |
| `create_pmm_api_key` (1352-1357) | infinite loop, no sleep |
| Go wrapper (`cmd/anydbver/anydbver.go:1182`) | `runtools.COMMAND_TIMEOUT*6` |

## 20. Where time goes (speed notes)

1. Git: on a cached checkout, 19 incremental `git fetch --depth` calls, `--unshallow`, `fetch --tags --force --all`, `reset`, `checkout` every run (215-231), under an exclusive lock, then a full `copytree` of the repo minus `.git` (253-254). A tag pinned release could use a single shallow fetch of that tag, or the raw `deploy/bundle.yaml` and `deploy/cr.yaml` from `raw.githubusercontent.com`.
2. Container startup: the script runs in a fresh base container shell; kubectl and yq downloads happen when missing in that container (`cmd/anydbver/anydbver.go:1179`), both unpinned (`stable`, `latest`).
3. Sequential infra: PMM, MinIO, cert-manager, ingress and operator are separate script runs and strictly sequential. MinIO and loki have no wait, so operators may start backups before MinIO is up.
4. Each `set_yaml` call spawns yq once per field (48-49); PXC can run about 8 yq processes, PG with images about 6 plus Docker Hub calls.
5. Every `kubectl wait` poll spawns a kubectl process (about 0.2 to 0.5 s each). `k8s_check_ready` and job waits use the 30 s kubectl default.
6. cert-manager webhook probe starts a `curlimages/curl` pod per attempt (878); PMM API key uses a Job per attempt (1313).
7. Docker Hub lookups (newest tags, tag exists) add up to 30 s each on slow networks, and only see the 100 most recently updated tags (455-456, 489).
8. `wait_for_cr_ready` after the pod-label wait adds the time to full cluster ready (up to 20 min), but never fails.
9. `helm repo update` for PMM, MinIO, jetstack, pmm-ha every run (903, 1072, 1254, 2607).

## 21. Bugs, dead code, surprises

1. `from distutils.version import StrictVersion` (10): distutils is removed in Python 3.12; the script fails to import on a 3.12+ base image.
2. `wait()` before `communicate()` with PIPE (37-38, 60-61): deadlock risk on large output; TimeoutExpired is uncaught.
3. `StrictVersion` on operator version crashes for non-numeric versions in `op_labels` for PG (732), `enable_pmm` (1376, 1450), `run_pg_operator` (659, unless `main`), PSMDB expose (2142, unless `main`), helm PG labels (1898), `cert_manager_ver_compat` (843-845). `pg_op_ver_at_least` (711-721) is the safe variant but only used in some places.
4. `run_pmm_server` reads `pmm["certificates"]` (1059) which exists only when `certs` was given (1985-1986): `--cert-manager` with `--pmm` lacking `certs` raises KeyError. anydbver's default pmm string includes `certs=self-signed`, which hides it.
5. Custom PMM certificates can never be used: `parse_settings` turns any `certs=` into `self-signed` (1985-1986), and the custom branch requires `!= "self-signed"` (1054-1057). The custom secret also goes to the current namespace with a MinIO error message (1063-1066).
6. PMM idempotency check uses perconalab labels for every chart (1068).
7. `create_pmm_api_key` busy loop with no sleep and no limit (1352-1357); Grafana API keys do not exist on PMM 3, so `json.loads(resp)["key"]` fails there (1358-1359).
8. `enable_minio` decides https from `minio_certs != ""` (1686-1688) while MinIO actually enables TLS only with cert-manager plus self-signed, or valid custom certs (1222-1223). `self-signed` without cert-manager gives an http MinIO but https endpoints in PXC/PSMDB CRs.
9. `enable_pgv2_s3` always uses https and port 443 (1459, 1479-1480) even when MinIO has no TLS; Crunchy's `enable_pgbackrest_s3` checks this but Percona PG via `enable_minio` does not. With `--backup-type s3 --backup-url` a URL without a port yields `:None` (1467).
10. PXC and PSMDB MinIO secrets are always `my-cluster-name-backup-s3` regardless of cluster name (1700, 1709, 1733); PSMDB relies on the operator repo's `deploy/backup-s3.yaml` content (1742-1743).
11. `users_secret` for PG computed before the default name (2097-2099).
12. `.+opspec.sslCA` typo in PG 1.x TLS yq expression (636).
13. PXC `--proxysql` yq expression uses `,` instead of `|` (2061).
14. PSMDB `--db-replicas` honoured only for `"1"`, `--db-shards` only for `"0"` (2153-2158); anydbver's DSL default replicas=3 means no change, but replicas=5 is silently ignored.
15. Crunchy default instance count in the readiness wait is 1 when `--db-replicas` is absent (2270), but the CR example size is not changed; mismatch is possible if the example has more.
16. `populate_pg_db` hardcodes `cluster1` and the 1.x label `name=cluster1` (2324-2325): SQL is never loaded on 2.x/3.x. `info_pg_operator` uses 1.x labels too (439).
17. `info_mongo_operator` prints `mongo` instead of `mongosh` (2302, 2308).
18. `merge_cr_yaml` and `yq_cmd_cr_yaml` use `os.system` with string concatenation and ignore the exit code (1297-1308); a failed merge goes unnoticed. `yq_cmd_cr_yaml` is never called (dead).
19. Dead code or args: `--operator-options`, `--helm-chart-version`, `--js` (only to a no-op), `populate_mongodb` (2312-2313), `cert_manager_ver_compat` (842-850, calls commented 2776, 2787), DBaaS registration block (1155-1160), commented wait at 1349, `soft_params` keys other than certs/dns, module `yq_path` duplicated by `args.yq`.
20. `--smart-update` inverted: setting it disables the smart update merge (2016).
21. PS helm forces cluster name `my-db` and installs `ps-db` without `--version` (1846-1850); PS has no backup, PMM secret, expose, db-version, populate or info support.
22. In `--helm` mode `setup_operator` is skipped, so PMM and MinIO are never installed on a helm run (2774-2784 vs 1997-2002).
23. `run_kube_fledged_helm` namespace creation is not idempotent (892-893).
24. nginx (ingress-nginx chart) gets nginxinc-only `controller.wildcardTLS.secret` keys (2407-2408); generated Ingress objects always use `ingressClassName: nginx` and nginx.org annotations (2447, 2467).
25. Loki datasource hardcodes `svc.cluster.local` (1149, 1151) instead of `--cluster-domain`.
26. Hardcoded passwords: PMM default `verysecretpassword1^` (1336, 1989); fixed base64 PXC/PSMDB system user passwords (1403-1410, 1432-1441); MinIO root `REPLACE-WITH-AWS-ACCESS-KEY` / `REPLACE-WITH-AWS-SECRET-KEY` (1265-1266). PMM password appears in a URL passed on the command line of a pod (1148, 1346).
27. The `sed s/: cluster1\>/: <name>/` style renames (2030, 2101, 2131, 2163, 2187) replace every matching value in the CR, not only `metadata.name`.
28. CNPG newest release fallback sorts file names as strings (270).
29. Failure exit code is always 1 (uncaught exception); the Go caller swallows the output unless a line starts with `fatal:` (`cmd/anydbver/anydbver.go:1184-1193`).
