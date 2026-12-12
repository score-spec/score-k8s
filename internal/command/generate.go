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
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"

	"dario.cat/mergo"
	"github.com/pkg/errors"
	"github.com/score-spec/score-go/framework"
	scoreloader "github.com/score-spec/score-go/loader"
	scoreschema "github.com/score-spec/score-go/schema"
	scoretypes "github.com/score-spec/score-go/types"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/yaml/kyaml"

	"github.com/score-spec/score-k8s/internal"
	"github.com/score-spec/score-k8s/internal/convert"
	"github.com/score-spec/score-k8s/internal/patching"
	"github.com/score-spec/score-k8s/internal/project"
	"github.com/score-spec/score-k8s/internal/provisioners"
	"github.com/score-spec/score-k8s/internal/provisioners/loader"
)

const (
	generateCmdOverridesFileFlag     = "overrides-file"
	generateCmdOverridePropertyFlag  = "override-property"
	generateCmdImageFlag             = "image"
	generateCmdOutputFlag            = "output"
	generateCmdNamespaceFlag         = "namespace"
	generateCmdGenerateNamespaceFlag = "generate-namespace"
	generateCmdFormatFlag            = "format"
)

const (
	outputFormatYaml  = "yaml"
	outputFormatKyaml = "kyaml"
)

var generateCmd = &cobra.Command{
	Use:   "generate",
	Args:  cobra.ArbitraryArgs,
	Short: "Convert one or more Score files into a set of Kubernetes manifests",
	Long: `The generate command will convert Score files in the current Score state into a combined set of Kubernetes
manifests. All resources and links between Workloads will be resolved and provisioned as required.

"score-k8s init" MUST be run first. An error will be thrown if the project directory is not present.
`,
	Example: `
  # Specify Score files
  score-k8s generate score.yaml *.score.yaml

  # Regenerate without adding new score files
  score-k8s generate

  # Provide a default container image for any containers with image=.
  score-k8s generate score.yaml --image=nginx:latest

  # Provide overrides when one score file is provided
  score-k8s generate score.yaml --override-file=./overrides.score.yaml --override-property=metadata.key=value

  # Patch resulting manifests
  score-k8s generate score.yaml --patch-manifests */*/metadata.annotations.key=value --patch-manifests Deployment/foo/spec.replicas=4

  # Set namespace for all resources
  score-k8s generate score.yaml --namespace=test-ns

  # Generate namespace manifest and set namespace for all resources
  score-k8s generate score.yaml --namespace=test-ns --generate-namespace

  # Generate manifests in the KYAML format instead of YAML
  score-k8s generate score.yaml --format=kyaml`,
	SilenceErrors: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true

		// Check if generate-namespace is set without namespace
		generateNamespace, _ := cmd.Flags().GetBool(generateCmdGenerateNamespaceFlag)
		namespace, _ := cmd.Flags().GetString(generateCmdNamespaceFlag)
		if generateNamespace && namespace == "" {
			return fmt.Errorf("--namespace flag is required when using --generate-namespace")
		}

		outputFormat, _ := cmd.Flags().GetString(generateCmdFormatFlag)
		if outputFormat != outputFormatYaml && outputFormat != outputFormatKyaml {
			return fmt.Errorf("invalid --%s value %q, expected %q or %q", generateCmdFormatFlag, outputFormat, outputFormatYaml, outputFormatKyaml)
		}

		sd, ok, err := project.LoadStateDirectory(".")
		if err != nil {
			return fmt.Errorf("failed to load existing state directory: %w", err)
		} else if !ok {
			return fmt.Errorf("state directory does not exist, please run \"score-k8s init\" first")
		}
		state := &sd.State

		if len(args) != 1 && (cmd.Flags().Lookup(generateCmdOverridesFileFlag).Changed || cmd.Flags().Lookup(generateCmdOverridePropertyFlag).Changed || cmd.Flags().Lookup(generateCmdImageFlag).Changed) {
			return errors.Errorf("cannot use --%s, --%s, or --%s when 0 or more than 1 score files are provided", generateCmdOverridePropertyFlag, generateCmdOverridesFileFlag, generateCmdImageFlag)
		}

		slices.Sort(args)
		var validationErrors []string
		for _, arg := range args {
			var rawWorkload map[string]interface{}
			if raw, err := os.ReadFile(arg); err != nil {
				return errors.Wrapf(err, "failed to read input score file: %s", arg)
			} else if err = yaml.Unmarshal(raw, &rawWorkload); err != nil {
				return errors.Wrapf(err, "failed to decode input score file: %s", arg)
			}

			// Early validation: check for missing metadata before schema validation
			meta, ok := rawWorkload["metadata"].(map[string]interface{})
			if !ok {
				validationErrors = append(validationErrors, fmt.Sprintf("workload in file '%s' is missing required metadata", arg))
				continue
			}
			if name, _ := meta["name"].(string); name == "" {
				validationErrors = append(validationErrors, fmt.Sprintf("workload in file '%s' has empty metadata.name", arg))
				continue
			}

			// apply overrides

			if v, _ := cmd.Flags().GetString(generateCmdOverridesFileFlag); v != "" {
				if err := parseAndApplyOverrideFile(v, generateCmdOverridesFileFlag, rawWorkload); err != nil {
					return err
				}
			}

			// Now read, parse, and apply any override properties to the score files
			if v, _ := cmd.Flags().GetStringArray(generateCmdOverridePropertyFlag); len(v) > 0 {
				for _, overridePropertyEntry := range v {
					if rawWorkload, err = parseAndApplyOverrideProperty(overridePropertyEntry, generateCmdOverridePropertyFlag, rawWorkload); err != nil {
						return err
					}
				}
			}

			// Ensure transforms are applied (be a good citizen)
			if changes, err := scoreschema.ApplyCommonUpgradeTransforms(rawWorkload); err != nil {
				return fmt.Errorf("failed to upgrade spec: %w", err)
			} else if len(changes) > 0 {
				for _, change := range changes {
					slog.Info(fmt.Sprintf("Applying backwards compatible upgrade %s", change))
				}
			}

			var workload scoretypes.Workload
			if err = scoreschema.Validate(rawWorkload); err != nil {
				return errors.Wrapf(err, "invalid score file: %s", arg)
			} else if err = scoreloader.MapSpec(&workload, rawWorkload); err != nil {
				return errors.Wrapf(err, "failed to decode input score file: %s", arg)
			}
			workloadName := workload.Metadata["name"].(string)

			// Validate before relationships
			if err := validateContainerBefore(&workload); err != nil {
				return errors.Wrapf(err, "invalid score file: %s", arg)
			}

			// Apply image override
			for containerName, container := range workload.Containers {
				if container.Image == "." {
					if v, _ := cmd.Flags().GetString(generateCmdImageFlag); v != "" {
						container.Image = v
						slog.Info(fmt.Sprintf("Set container image for container '%s' to %s from --%s", containerName, v, generateCmdImageFlag))
						workload.Containers[containerName] = container
					} else {
						return errors.Errorf("failed to convert '%s' because container '%s' has no image and --image was not provided", arg, containerName)
					}
				}
			}

			var extras project.WorkloadExtras
			if existing, ok := state.Workloads[workloadName]; ok && existing.Extras.InstanceSuffix != "" {
				extras = existing.Extras
			} else {
				extrasBytes := make([]byte, 5)
				_, _ = rand.Read(extrasBytes)
				extras.InstanceSuffix = fmt.Sprintf("-%x", extrasBytes)
			}

			if state, err = state.WithWorkload(&workload, &arg, extras); err != nil {
				return errors.Wrapf(err, "failed to add score file to project: %s", arg)
			}
			slog.Info("Added score file to project", "file", arg)
		}

		if len(validationErrors) > 0 {
			return fmt.Errorf("validation failed:\n - %s", strings.Join(validationErrors, "\n - "))
		}

		if len(state.Workloads) == 0 {
			return errors.New("Project is empty, please add a score file")
		}

		if state, err = state.WithPrimedResources(); err != nil {
			return errors.Wrap(err, "failed to prime resources")
		}

		slog.Info("Primed resources", "#workloads", len(state.Workloads), "#resources", len(state.Resources))

		localProvisioners, err := loader.LoadProvisionersFromDirectory(sd.Path, loader.DefaultSuffix)
		if err != nil {
			return errors.Wrapf(err, "failed to load provisioners")
		}
		slog.Info("Loaded provisioners", "#provisioners", len(localProvisioners))

		state, err = provisioners.ProvisionResources(context.Background(), state, localProvisioners, namespace)
		if err != nil {
			return errors.Wrap(err, "failed to provision resources")
		}

		sd.State = *state
		if err := sd.Persist(); err != nil {
			return errors.Wrap(err, "failed to persist state file")
		}
		slog.Info("Persisted state file")

		outputManifests := make([]map[string]interface{}, 0)
		resIds, _ := state.GetSortedResourceUids()
		for _, id := range resIds {
			res := state.Resources[id]
			if len(res.Extras.Manifests) > 0 {
				for _, manifest := range res.Extras.Manifests {
					if p, ok := internal.FindFirstUnresolvedSecretRef("", manifest); ok {
						return errors.Errorf("unresolved secret ref in manifest: %s", p)
					}
					mSig := buildManifestSignature(manifest)
					outputManifests = slices.DeleteFunc(outputManifests, func(other map[string]interface{}) bool {
						if buildManifestSignature(other) == mSig {
							slog.Info(fmt.Sprintf("Overriding duplicate resource manifest %s", mSig))
							return true
						}
						return false
					})
					outputManifests = append(outputManifests, manifest)
				}
				slog.Info(fmt.Sprintf("Wrote %d resource manifests to manifests buffer for resource '%s'", len(res.Extras.Manifests), id))
			}
		}

		for _, workloadName := range slices.Sorted(maps.Keys(state.Workloads)) {
			manifests, err := convert.ConvertWorkload(state, workloadName)
			if err != nil {
				return errors.Wrapf(err, "workload: %s: failed to convert", workloadName)
			}
			for _, m := range manifests {
				subOut := new(bytes.Buffer)
				if err = internal.YamlSerializerInfo.Serializer.Encode(m.(runtime.Object), subOut); err != nil {
					return errors.Wrapf(err, "workload: %s: failed to serialise manifest %s", workloadName, m.GetName())
				}
				var intermediate map[string]interface{}
				_ = yaml.Unmarshal(subOut.Bytes(), &intermediate)
				if p, ok := internal.FindFirstUnresolvedSecretRef("", intermediate); ok {
					return errors.Errorf("unresolved secret ref in manifest: %s", p)
				}
				mSig := buildManifestSignature(intermediate)
				outputManifests = slices.DeleteFunc(outputManifests, func(other map[string]interface{}) bool {
					if buildManifestSignature(other) == mSig {
						slog.Debug(fmt.Sprintf("Overriding duplicate resource manifest %s", mSig))
						return true
					}
					return false
				})
				outputManifests = append(outputManifests, intermediate)
			}
			slog.Info(fmt.Sprintf("Wrote %d manifests to manifests buffer for workload '%s'", len(manifests), workloadName))
		}

		// Add namespace to manifests if specified
		if namespace != "" {
			for _, manifest := range outputManifests {
				// Skip namespace resources
				if kind, ok := manifest["kind"].(string); ok && kind == "Namespace" {
					continue
				}

				// Add namespace to metadata
				if metadata, ok := manifest["metadata"].(map[string]interface{}); ok {
					metadata["namespace"] = namespace
				}
			}

			// Generate namespace manifest if requested
			if generateNamespace {
				outputManifests = append([]map[string]interface{}{{
					"apiVersion": "v1",
					"kind":       "Namespace",
					"metadata": map[string]interface{}{
						"name": namespace,
						"labels": map[string]interface{}{
							"app.kubernetes.io/managed-by": "score-k8s",
						},
					},
				}}, outputManifests...)
			}
		}

		for i, content := range state.Extras.PatchingTemplates {
			slog.Info(fmt.Sprintf("Applying patching template %d", i+1))
			outputManifests, err = patching.PatchServices(state, outputManifests, content, namespace)
			if err != nil {
				return fmt.Errorf("failed to patch template %d: %w", i+1, err)
			}
		}

		out := new(bytes.Buffer)
		if outputFormat == outputFormatKyaml {
			enc := &kyaml.Encoder{}
			for _, manifest := range outputManifests {
				// FromObject writes the "---" document separator itself.
				if err := enc.FromObject(manifest, out); err != nil {
					return fmt.Errorf("failed to encode manifest as kyaml: %w", err)
				}
			}
		} else {
			for _, manifest := range outputManifests {
				out.WriteString("---\n")
				enc := yaml.NewEncoder(out)
				enc.SetIndent(2)
				if err := enc.Encode(manifest); err != nil {
					return fmt.Errorf("failed to encode manifest as yaml: %w", err)
				}
			}
		}
		v, _ := cmd.Flags().GetString(generateCmdOutputFlag)
		if v == "" {
			return fmt.Errorf("no output file specified")
		} else if v == "-" {
			_, _ = fmt.Fprint(cmd.OutOrStdout(), out.String())
		} else if err := os.WriteFile(v+".tmp", out.Bytes(), 0644); err != nil {
			return fmt.Errorf("failed to write output file: %w", err)
		} else if err := os.Rename(v+".tmp", v); err != nil {
			return fmt.Errorf("failed to complete writing output file: %w", err)
		} else {
			slog.Info(fmt.Sprintf("Wrote manifests to '%s'", v))
		}
		return nil
	},
}

func parseAndApplyOverrideFile(entry string, flagName string, spec map[string]interface{}) error {
	if raw, err := os.ReadFile(entry); err != nil {
		return fmt.Errorf("--%s '%s' is invalid, failed to read file: %w", flagName, entry, err)
	} else {
		slog.Info(fmt.Sprintf("Applying overrides from %s to workload", entry))
		var out map[string]interface{}
		if err := yaml.Unmarshal(raw, &out); err != nil {
			return fmt.Errorf("--%s '%s' is invalid: failed to decode yaml: %w", flagName, entry, err)
		} else if err := mergo.Merge(&spec, out, mergo.WithOverride); err != nil {
			return fmt.Errorf("--%s '%s' failed to apply: %w", flagName, entry, err)
		}
	}
	return nil
}

func parseAndApplyOverrideProperty(entry string, flagName string, spec map[string]interface{}) (map[string]interface{}, error) {
	parts := strings.SplitN(entry, "=", 2)
	if len(parts) != 2 {
		return nil, fmt.Errorf("--%s '%s' is invalid, expected a =-separated path and value", flagName, entry)
	}
	if parts[1] == "" {
		slog.Info(fmt.Sprintf("Overriding '%s' in workload", parts[0]))
		after, err := framework.OverridePathInMap(spec, framework.ParseDotPathParts(parts[0]), true, nil)
		if err != nil {
			return nil, fmt.Errorf("--%s '%s' could not be applied: %w", flagName, entry, err)
		}
		return after, nil
	} else {
		var value interface{}
		if err := yaml.Unmarshal([]byte(parts[1]), &value); err != nil {
			return nil, fmt.Errorf("--%s '%s' is invalid, failed to unmarshal value as json: %w", flagName, entry, err)
		}
		slog.Info(fmt.Sprintf("Overriding '%s' in workload", parts[0]))
		after, err := framework.OverridePathInMap(spec, framework.ParseDotPathParts(parts[0]), false, value)
		if err != nil {
			return nil, fmt.Errorf("--%s '%s' could not be applied: %w", flagName, entry, err)
		}
		return after, nil
	}
}

// buildManifestSignature builds a unique manifest signature for each manifest coming out of a resource. This is used
// to deduplicate resource manifests when they share state.
func buildManifestSignature(n map[string]interface{}) string {
	apiVersion, _ := n["apiVersion"].(string)
	kind, _ := n["kind"].(string)
	metadata, _ := n["metadata"].(map[string]interface{})
	namespace, _ := metadata["namespace"].(string)
	name, _ := metadata["name"].(string)
	return fmt.Sprintf("%s/%s/%s/%s", apiVersion, kind, namespace, name)
}

func init() {
	generateCmd.Flags().StringP(generateCmdOutputFlag, "o", "manifests.yaml", "The output manifests file to write the manifests to")
	generateCmd.Flags().String(generateCmdFormatFlag, outputFormatYaml, "The output format for the manifests: 'yaml' or 'kyaml'")
	generateCmd.Flags().String(generateCmdOverridesFileFlag, "", "An optional file of Score overrides to merge in")
	generateCmd.Flags().StringArray(generateCmdOverridePropertyFlag, []string{}, "An optional set of path=key overrides to set or remove")
	generateCmd.Flags().StringP(generateCmdImageFlag, "i", "", "An optional container image to use for any container with image == '.'")
	generateCmd.Flags().StringP(generateCmdNamespaceFlag, "n", "", "An optional namespace to set for all generated resources")
	generateCmd.Flags().Bool(generateCmdGenerateNamespaceFlag, false, "If true, generate a namespace manifest. Requires --namespace to be set")

	rootCmd.AddCommand(generateCmd)
}

// validateContainerBefore validates before relationships in a workload:
// - All container names referenced in before entries must exist
// - A container may not reference itself in a before entry
// - The before relationships must not contain cycles
// - ready: healthy is not supported in score-k8s
func validateContainerBefore(workload *scoretypes.Workload) error {
	containerNames := make(map[string]struct{}, len(workload.Containers))
	for name := range workload.Containers {
		containerNames[name] = struct{}{}
	}

	errMsgs := []string{}

	// waitingFor maps a container name to the containers it references in its before field.
	waitingFor := make(map[string][]string)
	for containerName, container := range workload.Containers {
		for dep, entry := range container.Before {
			if dep == containerName {
				errMsgs = append(errMsgs, fmt.Sprintf("container %q has a self-referencing before entry", containerName))
				continue
			}
			if _, exists := containerNames[dep]; !exists {
				errMsgs = append(errMsgs, fmt.Sprintf("container %q before refers to unknown container %q", containerName, dep))
				continue
			}
			if entry.Ready == scoretypes.ReadyHealthy {
				errMsgs = append(errMsgs, fmt.Sprintf("container %q before %q: ready 'healthy' is not supported in score-k8s, Kubernetes initContainers don't support health-based gating", containerName, dep))
				continue
			}
			waitingFor[containerName] = append(waitingFor[containerName], dep)
		}
	}

	// DFS cycle detection using white/gray/black coloring.
	const (
		white = 0
		gray  = 1
		black = 2
	)
	color := make(map[string]int)
	var dfs func(node string) bool
	dfs = func(node string) bool {
		color[node] = gray
		for _, dep := range waitingFor[node] {
			if color[dep] == gray {
				return true
			}
			if color[dep] == white {
				if dfs(dep) {
					return true
				}
			}
		}
		color[node] = black
		return false
	}
	for name := range workload.Containers {
		if color[name] == white && dfs(name) {
			errMsgs = append(errMsgs, "containers before relationships contain a cycle")
			break
		}
	}

	if len(errMsgs) > 0 {
		return fmt.Errorf("%s", strings.Join(errMsgs, "; "))
	}
	return nil
}
