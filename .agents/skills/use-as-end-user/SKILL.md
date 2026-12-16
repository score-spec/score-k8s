---
name: score-k8s
description: Help end users deploy a Score workload to Kubernetes with score-k8s, the Score reference implementation for Kubernetes. Use when someone wants to turn a score.yaml into Kubernetes manifests, deploy an app and its dependencies (Postgres, Redis, S3, RabbitMQ, ...) to a cluster with kubectl, wire resources into container variables, expose a workload through a route, override a Score file, patch the generated manifests, write a custom provisioner, or debug score-k8s init/generate errors.
---

# score-k8s for end users

`score-k8s` converts one or more [Score](https://docs.score.dev) workload files (`score.yaml`) into a single YAML file of Kubernetes manifests (`manifests.yaml`), and provisions the resources they declare (databases, queues, buckets, ...) as extra manifests in that same file.

The user writes the *what* (containers, ports, resources) in Score. `score-k8s` produces the *how* (`manifests.yaml`) and `kubectl` applies it.

The same Score file also works with [score-compose](https://github.com/score-spec/score-compose) for local Docker Compose development. If the user only wants to run locally, point them there.

## Prerequisites

- A Kubernetes cluster and `kubectl` with a working context (`kubectl config current-context`). A local `kind` or Docker Desktop cluster is fine for trying things out.
- `score-k8s` on the PATH (`score-k8s --version`). Install options: `brew install score-spec/tap/score-k8s`, a binary from the [GitHub releases](https://github.com/score-spec/score-k8s/releases), `go install github.com/score-spec/score-k8s/cmd/score-k8s@latest`, or the [install guide](https://docs.score.dev/docs/score-implementation/score-k8s/#installation).

If the CLI is missing, tell the user how to install it. Don't download or install anything on their behalf without asking. Never run `kubectl apply` or `kubectl delete` against a cluster without the user confirming which context and namespace to use.

## The core loop

```bash
score-k8s init                           # once per directory: creates .score-k8s/ and a sample score.yaml
# edit score.yaml
score-k8s generate score.yaml            # writes manifests.yaml
kubectl apply -f manifests.yaml          # deploy (add -n <ns> to pick a namespace)
kubectl get pods
kubectl delete -f manifests.yaml         # tear down
```

Things worth knowing about this loop:

- `init` must come first. `generate` fails if the `.score-k8s` state directory is missing.
- `init` flags: `-f/--file` (sample file name), `--no-sample` (don't write a sample `score.yaml`, use this when one already exists), `--provisioners <uri>`, `--patch-templates <uri>`, `--no-default-provisioners`. Running `init` again in an initialised directory is safe: an existing `zz-default.provisioners.yaml` is kept.
- `.score-k8s/` holds state: workloads added so far, generated resource names, **passwords and other secrets in clear text**, and provisioner files. Keep it out of git (this repo's `.gitignore` ignores `.score-k8s/` and `manifests.yaml`). Re-running `generate` reuses the stored values, so the output is stable. Deleting `.score-k8s/` resets everything.
- **State accumulates.** `generate a.yaml` then `generate b.yaml` gives a manifests file containing both workloads. After editing a Score file, run `generate` on it again to update that workload. `generate` with no arguments regenerates from the stored workloads.
- `-o/--output` changes the output file (`-o -` prints to stdout). `--format kyaml` writes [KYAML](https://kubernetes.io/blog/2025/07/28/kubernetes-v1-34-sneak-peek/#support-for-kyaml-a-kubernetes-dialect-of-yaml) instead of YAML; `kubectl` accepts both.
- Namespaces: by default no namespace is written in the manifests, so they follow `kubectl apply -n <ns>`. `--namespace <ns>` stamps it on every manifest, and with `--generate-namespace` a `Namespace` manifest is added first. Secret references are assumed to be in the same namespace as the workload.

## Writing a score.yaml

```yaml
apiVersion: score.dev/v1b1
metadata:
  name: my-app                       # workload name; also drives the Deployment and Service names
containers:
  web:
    image: nginx:alpine              # or "." plus --image, see below
    variables:
      LOG_LEVEL: debug
      DB_HOST: ${resources.db.host}
      DB_USER: ${resources.db.username}
      DB_PASSWORD: ${resources.db.password}   # becomes a Secret reference, not plain text
      DB_NAME: ${resources.db.name}
    files:
      - target: /etc/app/config.txt
        content: "name=${metadata.name}"
    volumes:
      - source: ${resources.data}
        target: /data
service:
  ports:
    http:
      port: 8080
      targetPort: 80
resources:
  db:
    type: postgres
  data:
    type: volume
```

Placeholders and escaping, the most common source of confusion:

- `${resources.<name>.<output>}` and `${metadata.<key>}` are resolved by `score-k8s` at generate time, in `variables` and in inline file `content`. Escape a literal dot in a key with a backslash.
- To pass a literal `${FOO}` through to the container, write `$${FOO}`. This is required in `command`/`args` strings that use shell variables, for example `args: ["-c", "echo $${GREETING}"]`.
- Files with `source:` are not interpolated. `content:` is, unless `noExpand: true`. `binaryContent:` is base64 and is not interpolated.
- **Secret outputs** (for example a database password) are emitted as references to Kubernetes `Secret`s. They work in container `variables` (as `secretKeyRef`) and in file `content`. They cannot be embedded inside another string in places where a reference is not supported, so prefer one variable per secret output over a pre-built connection string.

Workload kind: a `Deployment` with 1 replica is generated by default. Set the workload annotation `k8s.score.dev/kind: StatefulSet` under `metadata.annotations` to get a `StatefulSet` (this also lets volume provisioners return claim templates). The number of replicas is not configurable in Score, see "Changing the generated manifests" below.

Resource identity:

- Each resource entry is independent by default: two workloads that each declare `type: redis` get two Redis instances.
- Add `id: shared-cache` to the resource in each workload to **share** one instance across workloads.
- Resource UIDs look like `redis.default#shared-cache` (shared) or `redis.default#my-app.cache` (private to workload `my-app`, resource name `cache`). `class` defaults to `default`.

## Built-in resource types

`score-k8s init` installs provisioners for: `service-port`, `volume`, `dns`, `route`, `postgres`, `postgres-instance`, `redis`, `mysql`, `mongodb`, `amqp` (RabbitMQ), `mssql`, `s3` (MinIO), `kafka-topic`. (`example-provisioner-resource` is a demo only.) Most of them deploy a workload into the cluster, so the cluster must be able to pull the images (the defaults are `mirror.gcr.io` and similar public images).

Always confirm what a project has available rather than trusting a list:

```bash
score-k8s provisioners list                # type, class, params, outputs, description
score-k8s resources list                   # provisioned resource UIDs
score-k8s resources get-outputs 'postgres.default#my-app.db' --format yaml
```

Outputs per type (use them as `${resources.<name>.<output>}`):

| Type | Params | Outputs |
| --- | --- | --- |
| `volume` | | `source` (an `emptyDir` by default) |
| `service-port` | `workload`, `port` | `hostname`, `port` |
| `dns` | | `host` (a random `*.localhost` name) |
| `route` | `host`, `port`, `path` | (none) |
| `postgres` | | `host`, `port`, `name`/`database`, `username`, `password` |
| `postgres-instance` | | `host`, `port`, `username`, `password` |
| `mysql` | | `host`, `port`, `name`/`database`, `username`, `password` |
| `redis` | | `host`, `port`, `username`, `password` |
| `mongodb` | | `host`, `port`, `name`/`database`, `username`, `password`, `connection` |
| `amqp` | | `host`, `port`, `vhost`, `username`, `password` |
| `mssql` | | `server`, `port`, `database`, `username`, `password`, `connection` |
| `s3` | | `bucket`, `endpoint`, `region`, `access_key_id`, `secret_key`, `aws_access_key_id`, `aws_secret_key` |
| `kafka-topic` | | `host`, `port`, `name`, `num_partitions` |

The default `volume` is an `emptyDir`, so data does **not** survive a pod restart. For real persistence, write a `volume` provisioner that returns a `persistentVolumeClaim` (or claim templates with a StatefulSet workload).

## Common tasks

### Reach a workload from outside the cluster

Nothing is exposed by default. Options:

1. **Port-forward** for quick checks: `kubectl port-forward svc/<service-name> 8080:8080`. Find the Service name with `kubectl get svc`.
2. **`route` + `dns` resources**, which generate a Gateway API `HTTPRoute`:

   ```yaml
   resources:
     dns:
       type: dns
     route:
       type: route
       params:
         host: ${resources.dns.host}
         path: /
         port: 8080            # the key or number under service.ports
   ```

   The default `route` provisioner assumes the cluster has the **Gateway API CRDs and an implementation, with a `Gateway` named `default`**, in the target namespace. The default `dns` provisioner only invents a `*.localhost` name; for real DNS, replace it with a provisioner matching your external-dns setup. `params.path` must start with `/` and not end with one, and `params.host` must be a valid hostname.
3. Your own `Ingress`/`LoadBalancer`, added through a patch template (below) or applied separately.

For a local cluster recipe (kind + Gateway API + NGINX Gateway Fabric), see the "How do I test score-k8s with kind" section of the repo README.

### Build your own image

Use `image: .` in the Score file and give `generate` the image to use:

```bash
docker build -t my-app:dev .
kind load docker-image my-app:dev        # or push to a registry the cluster can pull from
score-k8s generate score.yaml --image my-app:dev
```

`score-k8s` does not build images. A container with `image: .` and no `--image` is an error, and `--image` only works when a single Score file is generated.

### Override Score without touching score.yaml

```bash
score-k8s generate score.yaml --overrides-file dev.score.yaml
score-k8s generate score.yaml --override-property 'containers.web.variables.DEBUG="true"'
score-k8s generate score.yaml --override-property 'resources.thing='   # remove a key
```

The flag is `--overrides-file` (plural); the help text example spells it `--override-file`, which will not work. Both override flags require **exactly one** Score file on the command line. `--override-property` values are parsed as YAML.

### Changing the generated manifests

Score cannot express replicas, security contexts, service accounts, node selectors, ingress, and similar. Choose, in order of preference:

1. **Kustomize** over the generated file: `kubectl apply -k`.
2. **Patch templates**: Go templates (with [sprig](https://masterminds.github.io/sprig/) functions) that output a list of `{op: set|delete, path, value, description}` patches. They run on every `generate`.

   ```bash
   score-k8s init --patch-templates ./patching.tpl
   ```

   Inputs are `.Manifests` (the generated list) and `.Workloads` (name to Score spec). Paths are dot-separated, numeric segments index arrays, `-1` appends. Example, 3 replicas for the workload `example`:

   ```
   {{ range $i, $m := .Manifests }}
   {{ if and (eq $m.kind "Deployment") (eq (dig "metadata" "annotations" "k8s.score.dev/workload-name" "" $m) "example") }}
   - op: set
     path: {{ $i }}.spec.replicas
     value: 3
     description: Increase the replicas for the example deployment
   {{ end }}
   {{ end }}
   ```

   Do `delete` operations last, since they shift indexes. `generate -v` logs each applied patch description.
3. Scale in-cluster after deploying: `kubectl scale --replicas=3 deployment/<workload>`.

### Multiple workloads, service-to-service calls

Generate them together, or one after another, then use a `service-port` resource to find the other workload:

```yaml
resources:
  api:
    type: service-port
    params: { workload: workload-a, port: web }   # port is the key under service.ports in workload-a
# then ${resources.api.hostname} and ${resources.api.port}
```

Kubernetes does not order pod startup, so the caller should retry until the dependency is up. The target workload must be in the same `score-k8s` state (generated in this project) and, without `--namespace`, deployed to the same namespace.

### Custom resource types or different defaults

This is where `score-k8s` is meant to be tailored. Kubernetes has no single right answer for "a database" (Helm chart, operator CRD, cloud operator, ...), so teams are expected to supply provisioners matching their cluster.

Install one with `init --provisioners <uri>` (file, `https://`, `git-https://`, `oci://`, or `-` for stdin), or drop a `*.provisioners.yaml` file into `.score-k8s/`. Files load in lexicographic order and the first match on `type`/`class`/`id` wins, so custom files sort ahead of `zz-default.provisioners.yaml`.

A provisioner is either a `template://` (Go template, evaluated by `score-k8s`) or a `cmd://` (a command or script that is called). Template provisioners have these optional sections: `init` (random initial values), `state` (persisted between `generate` runs, use `dig` to keep old values), `shared` (state shared across resources), `outputs` (what `${resources.x.y}` resolves to), `manifests` (Kubernetes objects added to the output), plus `expected_outputs` and `supported_params`. Worked references:

- The commented example provisioners at the top of [zz-default.provisioners.yaml](../../../internal/provisioners/default/zz-default.provisioners.yaml), and the real `postgres`, `redis`, `route` ones below it.
- [community-provisioners](https://github.com/score-spec/community-provisioners).
- `score-k8s init --help`.

Template functions worth knowing: `encodeSecretRef <secret name> <key>` returns an output that becomes a `secretKeyRef`, so a password can be a Secret created in `manifests` without ever appearing in plain text in the workload. Put `k8s.score.dev/source-workload`, `resource-uid` and `resource-guid` annotations on emitted manifests, like the defaults do.

## What to know about limits

- `generate` only produces YAML. It does not talk to the cluster, so it cannot check that CRDs, a Gateway, or an ingress controller exist. Missing ones show up at `kubectl apply` time.
- **Resource cleanup is not implemented.** `kubectl delete -f manifests.yaml` removes the objects, but `score-k8s` has no deprovision step and does not remove state. PersistentVolumeClaims, external resources and anything made by `cmd://` provisioners may need manual cleanup. Removing a workload from the state is done by deleting `.score-k8s` or editing `.score-k8s/state.yaml`.
- Default provisioners are demo-grade: single-replica, no backups, `emptyDir` storage, passwords stored in `.score-k8s/state.yaml`. Don't present them as production databases.

## Troubleshooting

Common errors:

| Symptom | Likely cause and fix |
| --- | --- |
| `generate` fails because the state directory does not exist | Run `score-k8s init` first, in the same directory. |
| `container '...' has no image and --image was not provided` | The container has `image: .`. Pass `--image <name:tag>`, or put a real image in the Score file. |
| `cannot use --override-property, --overrides-file, or --image when 0 or more than 1 score files are provided` | These need exactly one Score file argument. Pass the file explicitly. |
| `unknown flag: --override-file` | The flag is `--overrides-file`. |
| `resource '...' is not supported by any provisioner` | The type is not in `provisioners list`. Fix the typo, or install a provisioner for it. |
| `unresolved secret ref in manifest` | A secret output (e.g. a password) was used somewhere that cannot take a Secret reference, such as inside a provisioner-emitted manifest. Use it only in container `variables` or file `content`. |
| `--patch-manifests` is an unknown flag | It appears in the `generate --help` examples but is not implemented. Use `--patch-templates` at `init`, or Kustomize. |
| `unknown workload` / `unknown service port` from `service-port` | `params.workload` must match a workload already in the state, `params.port` a key under its `service.ports`. |
| `route` fails with a `params.path`, `params.host` or `params.port` message | Path starts with `/` and does not end with one, host is a valid hostname, port is a named service port or its number. |
| `HTTPRoute` rejected by `kubectl apply` ("no matches for kind") | Gateway API CRDs are not installed in the cluster. |
| Route applied but nothing answers | No `Gateway` named `default`, or no controller for its `gatewayClassName`. Check `kubectl get gateway,httproute`. |
| Pod stuck in `ImagePullBackOff` | Image is not reachable from the cluster: load it into kind (`kind load docker-image`), or push to a registry. |
| Pod `CreateContainerConfigError` mentioning a secret | The Secret is in another namespace or was not applied. Use one namespace consistently (`--namespace` at generate time, or `-n` at apply time). |
| Placeholder resolves to nothing or fails | The output name is not in the provisioner's `expected_outputs`. Compare with `provisioners list` and `resources get-outputs`. |
| Values changed unexpectedly after a re-run | State was reset (deleted `.score-k8s`). Passwords and names are regenerated, so existing in-cluster databases will not match. |

A quick checklist when something looks wrong:

1. `score-k8s --version` — is it recent enough for the feature being used?
2. `score-k8s generate ... -v` (repeat `-v` for more detail) shows what was provisioned, which patches ran, and why something failed.
3. Read the generated `manifests.yaml`, and validate it without changing anything: `kubectl apply --dry-run=server -f manifests.yaml` (use `--dry-run=client` when no cluster is reachable).
4. `score-k8s resources get-outputs <uid>` to see what a placeholder actually resolves to.
5. After applying: `kubectl get pods,svc`, `kubectl describe pod <pod>`, `kubectl logs deploy/<workload>`.
6. When a stale state is suspected, `rm -rf .score-k8s manifests.yaml`, then `init` and `generate` again. This regenerates passwords and resource names. Objects already in the cluster are untouched, so delete them first with `kubectl delete -f manifests.yaml` if they should be recreated.

## Working style for the assistant

- Prefer commands the user can copy-paste in order, and show the expected effect (the manifest kinds that appear, the file written).
- Read the user's `score.yaml` before suggesting changes. Validate placeholders against `provisioners list` output when the project may have custom provisioners.
- Inspect with `generate`, `--dry-run` and read-only `kubectl get/describe/logs` freely. Treat `kubectl apply`, `delete` and anything that changes a cluster as the user's call: confirm the context and namespace first (`kubectl config current-context`).
- Never put real secrets in `score.yaml`. Resource passwords from default provisioners are random, but they are stored in `.score-k8s/state.yaml` and in the generated Secret manifests, so neither file belongs in git.
- This tool targets Kubernetes. If the user only wants to run locally with Docker, point to [score-compose](https://github.com/score-spec/score-compose) with the same Score file.
- Docs: <https://docs.score.dev>. Repo README: FAQ for namespaces, KYAML, patch templates and testing with kind.
