// Copyright 2024 The Score Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package command

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/score-spec/score-k8s/internal/project"
)

func changeToDir(t *testing.T, dir string) string {
	t.Helper()
	wd, _ := os.Getwd()
	require.NoError(t, os.Chdir(dir))
	t.Cleanup(func() {
		require.NoError(t, os.Chdir(wd))
	})
	return dir
}

func changeToTempDir(t *testing.T) string {
	return changeToDir(t, t.TempDir())
}

func TestGenerateWithoutInit(t *testing.T) {
	_ = changeToTempDir(t)
	stdout, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"generate"})
	assert.EqualError(t, err, "state directory does not exist, please run \"score-k8s init\" first")
	assert.Equal(t, "", stdout)
}

func TestGenerateWithoutScoreFiles(t *testing.T) {
	_ = changeToTempDir(t)
	stdout, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	assert.NoError(t, err)
	assert.Equal(t, "", stdout)
	stdout, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{"generate"})
	assert.EqualError(t, err, "Project is empty, please add a score file")
	assert.Equal(t, "", stdout)
}

func TestInitAndGenerateWithBadFile(t *testing.T) {
	td := changeToTempDir(t)
	stdout, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	assert.NoError(t, err)
	assert.Equal(t, "", stdout)

	assert.NoError(t, os.WriteFile(filepath.Join(td, "thing"), []byte(`"blah"`), 0644))

	stdout, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{"generate", "thing"})
	assert.EqualError(t, err, "failed to decode input score file: thing: yaml: unmarshal errors:\n  line 1: cannot unmarshal !!str `blah` into map[string]interface {}")
	assert.Equal(t, "", stdout)
}

func TestInitAndGenerateWithBadScore(t *testing.T) {
	td := changeToTempDir(t)
	stdout, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	assert.NoError(t, err)
	assert.Equal(t, "", stdout)

	assert.NoError(t, os.WriteFile(filepath.Join(td, "thing"), []byte(`{}`), 0644))

	stdout, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{"generate", "thing"})
	assert.EqualError(t, err, "validation failed:\n - workload in file 'thing' is missing required metadata")
	assert.Equal(t, "", stdout)
}

func TestGenerateWithNamespace(t *testing.T) {
	td := changeToTempDir(t)
	stdout, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	require.NoError(t, err)
	assert.Equal(t, "", stdout)

	// Create a basic score file
	assert.NoError(t, os.WriteFile(filepath.Join(td, "score.yaml"), []byte(`apiVersion: score.dev/v1b1
metadata:
  name: example
containers:
  main:
    image: nginx:latest`), 0644))
}

func TestGenerateWithNamespaceFlag(t *testing.T) {
	td := changeToTempDir(t)
	stdout, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	require.NoError(t, err)
	assert.Equal(t, "", stdout)

	// Create a basic score file
	assert.NoError(t, os.WriteFile(filepath.Join(td, "score.yaml"), []byte(`apiVersion: score.dev/v1b1
metadata:
  name: example
containers:
  main:
    image: nginx:latest`), 0644))

	// Test with namespace flag
	stdout, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{
		"generate", "-o", "manifests.yaml",
		"--namespace", "test-ns",
		"--", "score.yaml",
	})
	require.NoError(t, err)

	// Read and parse the generated manifests
	manifests, err := os.ReadFile("manifests.yaml")
	require.NoError(t, err)

	// Check that namespace is set in manifests
	assert.Contains(t, string(manifests), "namespace: test-ns")
	// Check that no namespace resource is created
	assert.NotContains(t, string(manifests), "kind: Namespace")
}

func TestGenerateWithGenerateNamespaceFlag(t *testing.T) {
	td := changeToTempDir(t)
	stdout, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	require.NoError(t, err)
	assert.Equal(t, "", stdout)

	// Create a basic score file
	assert.NoError(t, os.WriteFile(filepath.Join(td, "score.yaml"), []byte(`apiVersion: score.dev/v1b1
metadata:
  name: example
containers:
  main:
    image: nginx:latest`), 0644))

	// Test with generate-namespace flag without namespace
	stdout, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{
		"generate", "-o", "manifests.yaml",
		"--generate-namespace",
		"--", "score.yaml",
	})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "namespace flag is required when using --generate-namespace")
}

func TestGenerateWithNamespaceAndGenerateNamespaceFlags(t *testing.T) {
	td := changeToTempDir(t)
	stdout, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	require.NoError(t, err)
	assert.Equal(t, "", stdout)

	// Create a basic score file
	assert.NoError(t, os.WriteFile(filepath.Join(td, "score.yaml"), []byte(`apiVersion: score.dev/v1b1
metadata:
  name: example
containers:
  main:
    image: nginx:latest`), 0644))

	// Test with both namespace and generate-namespace flags
	stdout, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{
		"generate", "-o", "manifests.yaml",
		"--namespace", "test-ns",
		"--generate-namespace",
		"--", "score.yaml",
	})
	require.NoError(t, err)

	// Read and parse the generated manifests
	manifests, err := os.ReadFile("manifests.yaml")
	require.NoError(t, err)

	// Check that namespace resource is created
	assert.Contains(t, string(manifests), "kind: Namespace")
	// Check that namespace is set in manifests
	assert.Contains(t, string(manifests), "namespace: test-ns")
	// Check that namespace resource has correct name
	assert.Contains(t, string(manifests), "name: test-ns")
	// Check that namespace resource has correct label
	assert.Contains(t, string(manifests), "app.kubernetes.io/managed-by: score-k8s")
}

func TestInitAndGenerate_with_sample(t *testing.T) {
	td := changeToTempDir(t)
	stdout, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	require.NoError(t, err)
	assert.Equal(t, "", stdout)

	// write overrides file adding an extra resource
	assert.NoError(t, os.WriteFile(filepath.Join(td, "overrides.yaml"), []byte(`{"resources": {"foo": {"type": "example-provisioner-resource"}}}`), 0644))
	// generate using the default sample score file
	stdout, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{
		"generate", "-o", "manifests.yaml",
		"--overrides-file", "overrides.yaml",
		"--override-property", "containers.hello-world.variables.THING=${resources.foo.plaintext}",
		"--", "score.yaml",
	})
	require.NoError(t, err)
	assert.Equal(t, "", stdout)
	raw, err := os.ReadFile(filepath.Join(td, "manifests.yaml"))
	assert.NoError(t, err)
	assert.Contains(t, string(raw), "\nkind: ConfigMap\n")
	assert.Contains(t, string(raw), "\nkind: Service\n")
	assert.Contains(t, string(raw), "\nkind: Deployment\n")

	// check that state was persisted with the new sample structure
	sd, ok, err := project.LoadStateDirectory(td)
	assert.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, "score.yaml", *sd.State.Workloads["hello-world"].File)
	assert.Len(t, sd.State.Workloads, 1)
	// 3 resources from the sample (db, dns, route) + 1 from the overrides file (foo)
	assert.Len(t, sd.State.Resources, 4)
}

func TestInitAndGenerate_with_image_override(t *testing.T) {
	td := changeToTempDir(t)
	stdout, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	assert.NoError(t, err)
	assert.Equal(t, "", stdout)

	// write new score file
	assert.NoError(t, os.WriteFile(filepath.Join(td, "score.yaml"), []byte(`
apiVersion: score.dev/v1b1
metadata:
  name: example
containers:
  example:
    image: .
`), 0644))

	t.Run("generate but fail due to missing override", func(t *testing.T) {
		stdout, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{
			"generate", "-o", "manifests.yaml", "--", "score.yaml",
		})
		assert.EqualError(t, err, "failed to convert 'score.yaml' because container 'example' has no image and --image was not provided")
	})

	t.Run("generate with image", func(t *testing.T) {
		// generate with image
		stdout, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{
			"generate", "-o", "manifests.yaml", "--image", "busybox:latest", "--", "score.yaml",
		})
		assert.NoError(t, err)
		assert.Equal(t, "", stdout)
		raw, err := os.ReadFile(filepath.Join(td, "manifests.yaml"))
		assert.NoError(t, err)
		assert.Contains(t, string(raw), "---\napiVersion: apps/v1\nkind: Deployment\n")
	})
}

func TestInitAndGenerate_with_default_provisioners(t *testing.T) {
	td := changeToTempDir(t)
	stdout, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	assert.NoError(t, err)
	assert.Equal(t, "", stdout)

	// write new score file
	assert.NoError(t, os.WriteFile(filepath.Join(td, "score.yaml"), []byte(`
apiVersion: score.dev/v1b1
metadata:
  name: example
containers:
  example:
    image: nginx:latest
service:
  ports:
    web:
      port: 8080
resources:
  res-a:
    type: example-provisioner-resource
  res-b:
    type: volume
  res-c:
    type: dns
  res-d:
    type: route
    params:
      host: ${resources.res-c.host}
      path: /
      port: 8080
  res-e:
    type: postgres
  res-f:
    type: redis
`), 0644))

	// generate first
	stdout, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{
		"generate", "-o", "manifests.yaml", "--", "score.yaml",
	})
	assert.NoError(t, err)
	assert.Equal(t, "", stdout)
	raw, err := os.ReadFile(filepath.Join(td, "manifests.yaml"))
	assert.NoError(t, err)

	// generate second
	stdout, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{
		"generate", "-o", "manifests.yaml", "--", "score.yaml",
	})
	assert.NoError(t, err)
	assert.Equal(t, "", stdout)
	raw2, err := os.ReadFile(filepath.Join(td, "manifests.yaml"))
	assert.NoError(t, err)

	assert.Contains(t, string(raw), string(raw2))
}

func TestGenerateMultipleSpecsWithImage(t *testing.T) {
	td := changeToTempDir(t)
	stdout, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	assert.NoError(t, err)
	assert.Equal(t, "", stdout)
	assert.NoError(t, os.WriteFile(filepath.Join(td, "scoreA.yaml"), []byte(`
apiVersion: score.dev/v1b1
metadata:
  name: example-a
containers:
  hello:
    image: foo
`), 0644))
	assert.NoError(t, os.WriteFile(filepath.Join(td, "scoreB.yaml"), []byte(`
apiVersion: score.dev/v1b1
metadata:
  name: example-b
containers:
  hello:
    image: foo
`), 0644))
	stdout, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{
		"generate", "--image", "nginx:latest", "scoreA.yaml", "scoreB.yaml",
	})
	assert.EqualError(t, err, "cannot use --override-property, --overrides-file, or --image when 0 or more than 1 score files are provided")
	assert.Equal(t, "", stdout)
}

func TestDeduplicateResourceManifests(t *testing.T) {
	td := changeToTempDir(t)
	assert.NoError(t, os.WriteFile(filepath.Join(td, "score.yaml"), []byte(`
apiVersion: score.dev/v1b1
metadata:
  name: example-a
containers:
  hello:
    image: foo
resources:
  d1:
    type: dummy
  d2:
    type: dummy
`), 0644))
	_, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	require.NoError(t, err)
	assert.NoError(t, os.WriteFile(filepath.Join(td, ".score-k8s", "00.provisioners.yaml"), []byte(`
- uri: template://dummy
  type: dummy
  manifests: |
    - apiVersion: v1
      kind: Secret
      metadata:
        name: my-secret
      data:
        fruit: {{ b64enc "banana" }}
`), 0644))
	_, stderr, err := executeAndResetCommand(context.Background(), rootCmd, []string{"generate", "score.yaml"})
	t.Log(string(stderr))
	require.NoError(t, err)
	rawManifests, err := os.ReadFile(filepath.Join(td, "manifests.yaml"))
	require.NoError(t, err)
	assert.Equal(t, strings.Count(string(rawManifests), "kind: Secret"), 1, "failed to find in", string(rawManifests))
}

func TestPatchTemplatesOps(t *testing.T) {
	td := changeToTempDir(t)
	assert.NoError(t, os.WriteFile(filepath.Join(td, "score.yaml"), []byte(`
apiVersion: score.dev/v1b1
metadata:
  name: example
containers:
  hello:
    image: foo
`), 0644))
	assert.NoError(t, os.WriteFile(filepath.Join(td, "patch-1.tpl"), []byte(`
{{ range $i, $_ := .Manifests }}
- op: set
  path: {{ $i }}.metadata.annotations.custom\.annotation/key
  value: something
  description: Add an annotation
- op: set
  path: {{ $i }}.metadata.namespace
  value: production
  description: Set the namespace explicitly
{{ end }}
`), 0644))
	assert.NoError(t, os.WriteFile(filepath.Join(td, "patch-2.tpl"), []byte(`
- op: set
  path: -1
  value:
    apiVersion: v1
    kind: Secret
    metadata:
      name: my-secret
    data:
      fruit: {{ b64enc "banana" }}
  description: Add a secret
- op: set
  path: -1
  value:
    apiVersion: v1
    kind: Secret
    metadata:
      name: other-secret
    data:
      fruit: {{ b64enc "banana" }}
  description: Add another secret
`), 0644))
	assert.NoError(t, os.WriteFile(filepath.Join(td, "patch-3.tpl"), []byte(`
{{ range $i, $m := .Manifests }}
  {{ if eq (dig "metadata" "name" "" $m) "my-secret" }}
- op: delete
  path: {{ $i }}
  description: Delete a manifest that was added
  {{ end }}
{{ end }}
`), 0644))
	_, stderr, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init", "--patch-templates", "patch-1.tpl", "--patch-templates", "patch-2.tpl", "--patch-templates", "patch-3.tpl"})
	t.Log(string(stderr))
	require.NoError(t, err)
	_, stderr, err = executeAndResetCommand(context.Background(), rootCmd, []string{"generate", "score.yaml"})
	t.Log(string(stderr))
	require.NoError(t, err)
	rawManifests, err := os.ReadFile(filepath.Join(td, "manifests.yaml"))
	require.NoError(t, err)
	t.Log(string(rawManifests))
	assert.NotContains(t, string(rawManifests), "my-secret")
	assert.Contains(t, string(rawManifests), "other-secret")
	assert.Equal(t, strings.Count(string(rawManifests), "custom.annotation/key: something"), 1)
}

func TestPatchTemplatesStatefulSet(t *testing.T) {
	td := changeToTempDir(t)
	assert.NoError(t, os.WriteFile(filepath.Join(td, "score.yaml"), []byte(`
apiVersion: score.dev/v1b1
metadata:
  name: example
containers:
  hello:
    image: foo
`), 0644))
	assert.NoError(t, os.WriteFile(filepath.Join(td, "patch-1.tpl"), []byte(`
{{ range $i, $m := .Manifests }}
    {{ if and (eq $m.kind "Deployment") (ne (dig "metadata" "annotations" "k8s.score.dev/workload-name" "" $m) "") }}
- op: set
  path: {{ $i }}.kind
  description: Convert deployment to statefulset
  value: StatefulSet
- op: set
  path: {{ $i }}.spec.serviceName
  description: Set the service name
  value: {{ $m.metadata.name }}-headless-svc
- op: delete
  description: Remove any strategy field
  path: {{ $i }}.spec.strategy
- op: set
  path: -1
  value:
    apiVersion: v1
    kind: Service
    metadata:
      name: {{ $m.metadata.name }}-headless-svc
    spec:
      selector: {{ toRawJson $m.spec.selector.matchLabels }}
      clusterIP: None
      ports:
      - port: 99
        name: "99"
  description: Create the headless service
    {{ end }}
{{ end }}
`), 0644))
	_, stderr, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init", "--patch-templates", "patch-1.tpl"})
	t.Log(string(stderr))
	require.NoError(t, err)
	_, stderr, err = executeAndResetCommand(context.Background(), rootCmd, []string{"generate", "score.yaml"})
	t.Log(string(stderr))
	require.NoError(t, err)
	sd, ok, err := project.LoadStateDirectory(td)
	assert.NoError(t, err)
	assert.True(t, ok)
	rawManifests, err := os.ReadFile(filepath.Join(td, "manifests.yaml"))
	require.NoError(t, err)
	t.Log(string(rawManifests))
	assert.Equal(t, string(rawManifests), fmt.Sprintf(`---
apiVersion: apps/v1
kind: StatefulSet
metadata:
  annotations:
    k8s.score.dev/workload-name: example
  labels:
    app.kubernetes.io/instance: example%[1]s
    app.kubernetes.io/managed-by: score-k8s
    app.kubernetes.io/name: example
  name: example
spec:
  selector:
    matchLabels:
      app.kubernetes.io/instance: example%[1]s
  serviceName: example-headless-svc
  template:
    metadata:
      annotations:
        k8s.score.dev/workload-name: example
      labels:
        app.kubernetes.io/instance: example%[1]s
        app.kubernetes.io/managed-by: score-k8s
        app.kubernetes.io/name: example
    spec:
      containers:
        - image: foo
          name: hello
          resources: {}
status: {}
---
apiVersion: v1
kind: Service
metadata:
  name: example-headless-svc
spec:
  clusterIP: None
  ports:
    - name: "99"
      port: 99
  selector:
    app.kubernetes.io/instance: example%[1]s
`, sd.State.Workloads["example"].Extras.InstanceSuffix))
}

func TestGenerate_before_healthy_rejected(t *testing.T) {
	td := changeToTempDir(t)
	_, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	require.NoError(t, err)

	assert.NoError(t, os.WriteFile(filepath.Join(td, "score.yaml"), []byte(`
apiVersion: score.dev/v1b1
metadata:
  name: example
containers:
  init:
    image: my-app:latest
    before:
      app:
        ready: healthy
  app:
    image: my-app:latest
`), 0644))

	_, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{
		"generate", "-o", "manifests.yaml", "--", "score.yaml",
	})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "ready 'healthy' is not supported in score-k8s")
}

func TestGenerate_before_self_reference(t *testing.T) {
	td := changeToTempDir(t)
	_, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	require.NoError(t, err)

	assert.NoError(t, os.WriteFile(filepath.Join(td, "score.yaml"), []byte(`
apiVersion: score.dev/v1b1
metadata:
  name: example
containers:
  app:
    image: my-app:latest
    before:
      app:
        ready: complete
`), 0644))

	_, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{
		"generate", "-o", "manifests.yaml", "--", "score.yaml",
	})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "self-referencing before entry")
}

func TestGenerate_before_unknown_container(t *testing.T) {
	td := changeToTempDir(t)
	_, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	require.NoError(t, err)

	assert.NoError(t, os.WriteFile(filepath.Join(td, "score.yaml"), []byte(`
apiVersion: score.dev/v1b1
metadata:
  name: example
containers:
  init:
    image: my-app:latest
    before:
      nonexistent:
        ready: complete
`), 0644))

	_, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{
		"generate", "-o", "manifests.yaml", "--", "score.yaml",
	})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "refers to unknown container")
}

func TestGenerate_before_valid_complete(t *testing.T) {
	td := changeToTempDir(t)
	_, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	require.NoError(t, err)

	assert.NoError(t, os.WriteFile(filepath.Join(td, "score.yaml"), []byte(`
apiVersion: score.dev/v1b1
metadata:
  name: example
containers:
  migrate:
    image: my-app:latest
    command: ["migrate"]
    before:
      app:
        ready: complete
  app:
    image: my-app:latest
`), 0644))

	_, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{
		"generate", "-o", "manifests.yaml", "--", "score.yaml",
	})
	require.NoError(t, err)

	raw, err := os.ReadFile(filepath.Join(td, "manifests.yaml"))
	require.NoError(t, err)
	assert.Contains(t, string(raw), "initContainers")
	assert.Contains(t, string(raw), "name: migrate")
}

func TestGenerate_before_direct_cycle(t *testing.T) {
	td := changeToTempDir(t)
	_, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	require.NoError(t, err)

	// svc-a must start before svc-b, and svc-b must start before svc-a: there is no valid ordering.
	assert.NoError(t, os.WriteFile(filepath.Join(td, "score.yaml"), []byte(`
apiVersion: score.dev/v1b1
metadata:
  name: example
containers:
  svc-a:
    image: my-app:latest
    before:
      svc-b:
        ready: complete
  svc-b:
    image: my-app:latest
    before:
      svc-a:
        ready: complete
`), 0644))

	_, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{
		"generate", "-o", "manifests.yaml", "--", "score.yaml",
	})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "contain a cycle")
}

func TestGenerate_before_transitive_cycle(t *testing.T) {
	td := changeToTempDir(t)
	_, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	require.NoError(t, err)

	// A longer loop, svc-a -> svc-b -> svc-c -> svc-a, which is only caught by walking the graph rather than
	// by looking at a single before entry in isolation.
	assert.NoError(t, os.WriteFile(filepath.Join(td, "score.yaml"), []byte(`
apiVersion: score.dev/v1b1
metadata:
  name: example
containers:
  svc-a:
    image: my-app:latest
    before:
      svc-b:
        ready: complete
  svc-b:
    image: my-app:latest
    before:
      svc-c:
        ready: complete
  svc-c:
    image: my-app:latest
    before:
      svc-a:
        ready: started
`), 0644))

	_, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{
		"generate", "-o", "manifests.yaml", "--", "score.yaml",
	})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "contain a cycle")
}

func TestGenerate_before_chain_is_not_a_cycle(t *testing.T) {
	td := changeToTempDir(t)
	_, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	require.NoError(t, err)

	// A diamond: init-a and init-b both run before app, and init-a also runs before init-b.
	// Nodes get visited more than once here, so this guards against the cycle check mistaking
	// a re-visited node for a loop.
	assert.NoError(t, os.WriteFile(filepath.Join(td, "score.yaml"), []byte(`
apiVersion: score.dev/v1b1
metadata:
  name: example
containers:
  init-a:
    image: my-app:latest
    before:
      init-b:
        ready: complete
      app:
        ready: complete
  init-b:
    image: my-app:latest
    before:
      app:
        ready: complete
  app:
    image: my-app:latest
`), 0644))

	_, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{
		"generate", "-o", "manifests.yaml", "--", "score.yaml",
	})
	require.NoError(t, err)

	raw, err := os.ReadFile(filepath.Join(td, "manifests.yaml"))
	require.NoError(t, err)
	// init-a must be listed ahead of init-b, since Kubernetes runs init containers in list order.
	assert.Regexp(t, `(?s)initContainers.*name: init-a.*name: init-b`, string(raw))
}

func TestGenerate_output_is_deterministic(t *testing.T) {
	td := changeToTempDir(t)
	_, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init", "--no-sample"})
	require.NoError(t, err)

	// One file per generate call: executeAndResetCommand does not reset a flag's Changed state,
	// so once an earlier test has set --image, generate rejects zero or several files.
	for _, name := range []string{"worker", "web", "queue", "db", "cache", "api"} {
		assert.NoError(t, os.WriteFile(filepath.Join(td, name+".score.yaml"), []byte(fmt.Sprintf(`
apiVersion: score.dev/v1b1
metadata:
  name: %s
containers:
  main:
    image: nginx:latest
service:
  ports:
    http:
      port: 80
    https:
      port: 443
    metrics:
      port: 9090
    admin:
      port: 8081
`, name)), 0644))
		_, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{
			"generate", "-o", "manifests.yaml", "--", name + ".score.yaml",
		})
		require.NoError(t, err)
	}

	// The state file is reloaded on every run, so each run ranges over a newly built workloads map.
	var first string
	for i := 0; i < 10; i++ {
		_, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{
			"generate", "-o", "manifests.yaml", "--", "api.score.yaml",
		})
		require.NoError(t, err)
		raw, err := os.ReadFile(filepath.Join(td, "manifests.yaml"))
		require.NoError(t, err)
		if i == 0 {
			first = string(raw)
			continue
		}
		require.Equal(t, first, string(raw), "generate run %d produced different manifests", i)
	}

	var got []string
	decoder := yaml.NewDecoder(strings.NewReader(first))
	for {
		var doc struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
		}
		decErr := decoder.Decode(&doc)
		if decErr == io.EOF {
			break
		}
		require.NoError(t, decErr)
		got = append(got, doc.Kind+"/"+doc.Metadata.Name)
	}
	assert.Equal(t, []string{
		"Service/api", "Deployment/api",
		"Service/cache", "Deployment/cache",
		"Service/db", "Deployment/db",
		"Service/queue", "Deployment/queue",
		"Service/web", "Deployment/web",
		"Service/worker", "Deployment/worker",
	}, got, "workload manifests must be emitted in workload name order")
}

func TestGenerateWithKyamlFormat(t *testing.T) {
	td := changeToTempDir(t)
	stdout, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	require.NoError(t, err)
	assert.Equal(t, "", stdout)

	assert.NoError(t, os.WriteFile(filepath.Join(td, "score.yaml"), []byte(`apiVersion: score.dev/v1b1
metadata:
  name: example
containers:
  main:
    image: nginx:latest`), 0644))

	_, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{
		"generate", "-o", "manifests.yaml",
		"--format", "kyaml",
		"--", "score.yaml",
	})
	require.NoError(t, err)

	raw, err := os.ReadFile(filepath.Join(td, "manifests.yaml"))
	require.NoError(t, err)
	content := string(raw)

	// KYAML wraps mappings in braces and always double-quotes string values,
	// which is what sets it apart from the default YAML output.
	assert.Contains(t, content, `kind: "Deployment"`)
	assert.Contains(t, content, `apiVersion: "apps/v1"`)
	assert.Contains(t, content, "{")

	// KYAML is still valid YAML, so every emitted document must parse cleanly.
	decoder := yaml.NewDecoder(strings.NewReader(content))
	docCount := 0
	for {
		var doc map[string]interface{}
		decErr := decoder.Decode(&doc)
		if decErr == io.EOF {
			break
		}
		require.NoError(t, decErr)
		if doc != nil {
			docCount++
		}
	}
	assert.Positive(t, docCount)
}

func TestGenerateWithInvalidFormat(t *testing.T) {
	td := changeToTempDir(t)
	stdout, _, err := executeAndResetCommand(context.Background(), rootCmd, []string{"init"})
	require.NoError(t, err)
	assert.Equal(t, "", stdout)

	assert.NoError(t, os.WriteFile(filepath.Join(td, "score.yaml"), []byte(`apiVersion: score.dev/v1b1
metadata:
  name: example
containers:
  main:
    image: nginx:latest`), 0644))

	_, _, err = executeAndResetCommand(context.Background(), rootCmd, []string{
		"generate", "-o", "manifests.yaml",
		"--format", "json",
		"--", "score.yaml",
	})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), `invalid --format value "json"`)
}
