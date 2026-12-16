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

package convert

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/pkg/errors"
	"github.com/score-spec/score-go/framework"
	scoretypes "github.com/score-spec/score-go/types"
	v1 "k8s.io/api/apps/v1"
	coreV1 "k8s.io/api/core/v1"
	machineryMeta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/score-spec/score-k8s/internal"
	"github.com/score-spec/score-k8s/internal/project"
)

const (
	WorkloadKindDeployment  = "Deployment"
	WorkloadKindStatefulSet = "StatefulSet"

	SelectorLabelName      = "app.kubernetes.io/name"
	SelectorLabelInstance  = "app.kubernetes.io/instance"
	SelectorLabelManagedBy = "app.kubernetes.io/managed-by"
)

func ConvertWorkload(state *project.State, workloadName string) ([]machineryMeta.Object, error) {
	resOutputs, err := state.GetResourceOutputForWorkload(workloadName)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to generate outputs")
	}
	sf := framework.BuildSubstitutionFunction(state.Workloads[workloadName].Spec.Metadata, resOutputs)

	spec := state.Workloads[workloadName].Spec
	manifests := make([]machineryMeta.Object, 0, 1)

	kind := WorkloadKindDeployment
	if d, ok := internal.FindAnnotation(spec.Metadata, internal.WorkloadKindAnnotation); ok {
		kind = d
		if kind != WorkloadKindDeployment && kind != WorkloadKindStatefulSet {
			return nil, errors.Wrapf(err, "metadata: annotations: %s: unsupported workload kind", internal.WorkloadKindAnnotation)
		}
	}

	// containers and volumes here are fun..
	// we have to collect them all based on the parent paths they get mounted in and turn these into projected volumes
	// then add the projected volumes to the deployment
	volumes := make([]coreV1.Volume, 0)
	volumeClaimTemplates := make([]coreV1.PersistentVolumeClaim, 0)

	containers := make([]coreV1.Container, 0, len(spec.Containers))
	initContainers := make([]coreV1.Container, 0)
	containerNames := make([]string, 0, len(spec.Containers))
	for name := range spec.Containers {
		containerNames = append(containerNames, name)
	}
	slices.Sort(containerNames)

	commonLabels := map[string]string{
		SelectorLabelName:      workloadName,
		SelectorLabelInstance:  workloadName + state.Workloads[workloadName].Extras.InstanceSuffix,
		SelectorLabelManagedBy: "score-k8s",
	}

	for _, containerName := range containerNames {
		container := spec.Containers[containerName]
		c := coreV1.Container{
			Name:         containerName,
			Image:        container.Image,
			Command:      container.Command,
			Args:         container.Args,
			VolumeMounts: make([]coreV1.VolumeMount, 0),
		}

		c.Resources, err = convertContainerResources(container.Resources)
		if err != nil {
			return nil, errors.Wrapf(err, "containers.%s.resources: failed to convert", containerName)
		}

		c.Env, err = convertContainerVariables(container.Variables, sf)
		if err != nil {
			return nil, errors.Wrapf(err, "containers.%s.variables: failed to convert", containerName)
		}

		containerVolumes := make([]coreV1.Volume, 0)
		containerVolumeMounts := make([]coreV1.VolumeMount, 0)

		volSubstitutionFunction := func(ref string) (string, error) {
			if parts := framework.SplitRefParts(ref); len(parts) == 2 && parts[0] == "resources" {
				resName := parts[1]
				if res, ok := spec.Resources[resName]; ok {
					return string(framework.NewResourceUid(workloadName, resName, res.Type, res.Class, res.Id)), nil
				}
				return "", fmt.Errorf("resource '%s' does not exist", resName)
			}
			return sf(ref)
		}
		for _, target := range slices.Sorted(maps.Keys(container.Volumes)) {
			volume := container.Volumes[target]
			if mount, vol, claim, err := convertContainerVolume(target, volume, state.Resources, volSubstitutionFunction); err != nil {
				return nil, errors.Wrapf(err, "containers.%s.volumes.%s: failed to convert", containerName, target)
			} else {
				containerVolumeMounts = append(containerVolumeMounts, mount)
				if claim != nil {
					if kind != WorkloadKindStatefulSet {
						return nil, errors.Wrapf(err, "containers.%s.volumes.%s: volume claims can only be set on stateful sets", containerName, target)
					}
					// Claim names follow the same identity as volume names, so a claim-backed volume
					// mounted by several containers resolves to one template that must be emitted once.
					volumeClaimTemplates, err = appendVolumeClaimTemplates(volumeClaimTemplates, *claim)
					if err != nil {
						return nil, errors.Wrapf(err, "containers.%s.volumes.%s", containerName, target)
					}
				} else if vol != nil {
					containerVolumes = append(containerVolumes, *vol)
				}
			}
		}

		for _, target := range slices.Sorted(maps.Keys(container.Files)) {
			f := container.Files[target]
			if mount, cfg, vol, err := convertContainerFile(target, f, fmt.Sprintf("%s-%s-", workloadName, containerName), state.Workloads[workloadName].File, sf); err != nil {
				return nil, errors.Wrapf(err, "containers.%s.files.%s: failed to convert", containerName, target)
			} else {
				containerVolumeMounts = append(containerVolumeMounts, mount)
				if cfg != nil {
					manifests = append(manifests, cfg)
				}
				if vol != nil {
					containerVolumes = append(containerVolumes, *vol)
				}
			}
		}

		// collapse projected volume mounts
		containerVolumes, containerVolumeMounts, err = collapseVolumeMounts(containerVolumes, containerVolumeMounts)
		if err != nil {
			return nil, errors.Wrapf(err, "containers.%s.volumes: failed to combine projected volumes", containerName)
		}
		c.VolumeMounts = containerVolumeMounts
		// collapseVolumeMounts only dedupes within a single container, but the pod-level
		// volume list is shared across all containers. A volume referenced by more than one
		// container (e.g. an init container staging files into an emptyDir the main container
		// reads) must appear only once here, otherwise Kubernetes rejects the pod with a
		// "Duplicate value" error on spec.template.spec.volumes.
		volumes, err = appendPodVolumes(volumes, containerVolumes)
		if err != nil {
			return nil, errors.Wrapf(err, "containers.%s.volumes", containerName)
		}

		if container.LivenessProbe != nil {
			if c.LivenessProbe, err = buildProbe(container.LivenessProbe); err != nil {
				return nil, errors.Wrapf(err, "containers.%s.livenessProbe", containerName)
			}
		}
		if container.ReadinessProbe != nil {
			if c.ReadinessProbe, err = buildProbe(container.ReadinessProbe); err != nil {
				return nil, errors.Wrapf(err, "containers.%s.readinessProbe", containerName)
			}
		}

		// Classify container based on before entries
		switch classifyContainer(container) {
		case containerClassInit:
			initContainers = append(initContainers, c)
		case containerClassSidecar:
			restartAlways := coreV1.ContainerRestartPolicyAlways
			c.RestartPolicy = &restartAlways
			initContainers = append(initContainers, c)
		default:
			containers = append(containers, c)
		}
	}

	// Kubernetes starts init containers sequentially in the order they appear in the list, so the
	// before relationships have to be reflected in the slice order for chains like initA -> initB -> main.
	initContainers = orderInitContainers(initContainers, spec.Containers)

	// We want to apply the annotations from the workload onto the pod.
	// See the doc of buildPodAnnotations for what gets included here.
	podAnnotations := buildPodAnnotations(spec.Metadata)
	topLevelAnnotations := map[string]string{
		internal.AnnotationPrefix + "workload-name": workloadName,
	}

	if spec.Service != nil && len(spec.Service.Ports) > 0 {
		portList := make([]coreV1.ServicePort, 0, len(spec.Service.Ports))
		for _, portName := range slices.Sorted(maps.Keys(spec.Service.Ports)) {
			port := spec.Service.Ports[portName]
			var proto = coreV1.ProtocolTCP
			if port.Protocol != nil && *port.Protocol != "" {
				proto = coreV1.Protocol(strings.ToUpper(string(*port.Protocol)))
			}
			var targetPort = port.Port
			if port.TargetPort != nil && *port.TargetPort > 0 {
				targetPort = *port.TargetPort // Defaults to the published port
			}
			portList = append(portList, coreV1.ServicePort{
				Name:       portName,
				Port:       int32(port.Port),
				TargetPort: intstr.FromInt32(int32(targetPort)),
				Protocol:   proto,
			})
		}
		manifests = append(manifests, &coreV1.Service{
			TypeMeta: machineryMeta.TypeMeta{Kind: "Service", APIVersion: "v1"},
			ObjectMeta: machineryMeta.ObjectMeta{
				Name:        WorkloadServiceName(workloadName, spec.Metadata),
				Annotations: topLevelAnnotations,
				Labels:      commonLabels,
			},
			Spec: coreV1.ServiceSpec{
				Selector: map[string]string{
					SelectorLabelInstance: commonLabels[SelectorLabelInstance],
				},
				Ports: portList,
			},
		})
	}

	switch kind {
	case WorkloadKindDeployment:
		manifests = append(manifests, &v1.Deployment{
			TypeMeta: machineryMeta.TypeMeta{Kind: WorkloadKindDeployment, APIVersion: "apps/v1"},
			ObjectMeta: machineryMeta.ObjectMeta{
				Name:        workloadName,
				Annotations: topLevelAnnotations,
				Labels:      commonLabels,
			},
			Spec: v1.DeploymentSpec{
				Selector: &machineryMeta.LabelSelector{
					MatchLabels: map[string]string{
						SelectorLabelInstance: commonLabels[SelectorLabelInstance],
					},
				},
				Template: coreV1.PodTemplateSpec{
					ObjectMeta: machineryMeta.ObjectMeta{
						Labels:      commonLabels,
						Annotations: podAnnotations,
					},
					Spec: coreV1.PodSpec{
						InitContainers: initContainers,
						Containers:     containers,
						Volumes:        volumes,
					},
				},
			},
		})
	case WorkloadKindStatefulSet:

		// need to allocate a headless service here
		headlessServiceName := fmt.Sprintf("%s-headless-svc", workloadName)
		manifests = append(manifests, &coreV1.Service{
			TypeMeta: machineryMeta.TypeMeta{Kind: "Service", APIVersion: "v1"},
			ObjectMeta: machineryMeta.ObjectMeta{
				Name:        headlessServiceName,
				Annotations: topLevelAnnotations,
				Labels:      commonLabels,
			},
			Spec: coreV1.ServiceSpec{
				Selector: map[string]string{
					SelectorLabelInstance: commonLabels[SelectorLabelInstance],
				},
				ClusterIP: "None",
				Ports:     []coreV1.ServicePort{{Name: "default", Port: 99, TargetPort: intstr.FromInt32(99)}},
			},
		})

		manifests = append(manifests, &v1.StatefulSet{
			TypeMeta: machineryMeta.TypeMeta{Kind: WorkloadKindStatefulSet, APIVersion: "apps/v1"},
			ObjectMeta: machineryMeta.ObjectMeta{
				Name:        workloadName,
				Annotations: topLevelAnnotations,
				Labels:      commonLabels,
			},
			Spec: v1.StatefulSetSpec{
				Selector: &machineryMeta.LabelSelector{
					MatchLabels: map[string]string{
						SelectorLabelInstance: commonLabels[SelectorLabelInstance],
					},
				},
				ServiceName: headlessServiceName,
				Template: coreV1.PodTemplateSpec{
					ObjectMeta: machineryMeta.ObjectMeta{
						Labels:      commonLabels,
						Annotations: podAnnotations,
					},
					Spec: coreV1.PodSpec{
						InitContainers: initContainers,
						Containers:     containers,
						Volumes:        volumes,
					},
				},
				// So the puzzle here is how to get this from our volumes...
				VolumeClaimTemplates: volumeClaimTemplates,
			},
		})
	}

	return manifests, nil
}

// appendPodVolumes adds the given container-level volumes to the pod-level volume list,
// collapsing volumes that are shared across containers. Volume names are deterministic
// (derived from the identity of the volume source), so a volume mounted by multiple containers
// yields the same name each time; it must be emitted only once. A name that maps to two
// genuinely different volume definitions is a conflict and returns an error.
func appendPodVolumes(volumes []coreV1.Volume, additions []coreV1.Volume) ([]coreV1.Volume, error) {
	for _, add := range additions {
		if i := slices.IndexFunc(volumes, func(v coreV1.Volume) bool { return v.Name == add.Name }); i >= 0 {
			if !reflect.DeepEqual(volumes[i], add) {
				return nil, errors.Errorf("volume '%s' is mounted by multiple containers with conflicting definitions", add.Name)
			}
			continue
		}
		volumes = append(volumes, add)
	}
	return volumes, nil
}

// appendVolumeClaimTemplates adds a persistent volume claim template to the stateful set's list,
// skipping it when the same claim has already been added by another container. Claim names carry
// the identity of the volume source, so several containers mounting one claim-backed volume produce
// the same template repeatedly and Kubernetes rejects a stateful set that lists it more than once.
// Two different specs under one name are a genuine conflict and return an error.
func appendVolumeClaimTemplates(claims []coreV1.PersistentVolumeClaim, add coreV1.PersistentVolumeClaim) ([]coreV1.PersistentVolumeClaim, error) {
	if i := slices.IndexFunc(claims, func(c coreV1.PersistentVolumeClaim) bool { return c.Name == add.Name }); i >= 0 {
		if !reflect.DeepEqual(claims[i], add) {
			return nil, errors.Errorf("volume claim '%s' is mounted by multiple containers with conflicting definitions", add.Name)
		}
		return claims, nil
	}
	return append(claims, add), nil
}

func WorkloadServiceName(workloadName string, specMetadata map[string]interface{}) string {
	if d, ok := internal.FindAnnotation(specMetadata, internal.WorkloadServiceNameAnnotation); ok {
		return d
	}
	return workloadName
}

func buildProbe(probe *scoretypes.ContainerProbe) (*coreV1.Probe, error) {
	if input := probe.HttpGet; input != nil {
		ph := coreV1.ProbeHandler{
			HTTPGet: &coreV1.HTTPGetAction{
				Path:   input.Path,
				Port:   intstr.FromInt32(int32(input.Port)),
				Host:   internal.DerefOr(input.Host, ""),
				Scheme: coreV1.URIScheme(internal.DerefOr(input.Scheme, "")),
			},
		}
		if len(input.HttpHeaders) > 0 {
			h := make([]coreV1.HTTPHeader, 0, len(input.HttpHeaders))
			for _, header := range input.HttpHeaders {
				h = append(h, coreV1.HTTPHeader{Name: header.Name, Value: header.Value})
			}
			ph.HTTPGet.HTTPHeaders = h
		}
		return &coreV1.Probe{ProbeHandler: ph}, nil
	} else if probe.Exec != nil {
		return &coreV1.Probe{ProbeHandler: coreV1.ProbeHandler{
			Exec: &coreV1.ExecAction{
				Command: probe.Exec.Command,
			},
		}}, nil
	}
	return nil, fmt.Errorf("either httpGet or exec must be defined")
}

// containerClass represents the classification of a container.
type containerClass int

const (
	// containerClassRegular is a normal container in spec.containers.
	containerClassRegular containerClass = iota
	// containerClassInit is an init container that runs to completion (ready: complete).
	containerClassInit
	// containerClassSidecar is an init container with restartPolicy: Always (ready: started).
	containerClassSidecar
)

// classifyContainer determines whether a container should be placed in
// initContainers or regular containers based on its before entries.
func classifyContainer(c scoretypes.Container) containerClass {
	if len(c.Before) == 0 {
		return containerClassRegular
	}
	hasStarted := false
	for _, entry := range c.Before {
		switch entry.Ready {
		case scoretypes.ReadyStarted:
			hasStarted = true
		case scoretypes.ReadyComplete:
			// init container
		}
	}
	if hasStarted {
		return containerClassSidecar
	}
	return containerClassInit
}

// orderInitContainers sorts init containers so that a container which must start before another
// appears earlier in the list. Kubernetes runs init containers sequentially in list order, so a
// chain like initA -> initB -> main is only honoured if initA is listed before initB. Containers
// with no ordering constraint between them keep their existing alphabetical order, so the
// generated manifests stay deterministic.
//
// Cycles are rejected earlier during validation, but this function degrades gracefully if it ever
// sees one: any container it cannot place is appended in its original order rather than dropped.
func orderInitContainers(initContainers []coreV1.Container, specContainers map[string]scoretypes.Container) []coreV1.Container {
	if len(initContainers) < 2 {
		return initContainers
	}

	byName := make(map[string]coreV1.Container, len(initContainers))
	order := make([]string, 0, len(initContainers))
	for _, c := range initContainers {
		byName[c.Name] = c
		order = append(order, c.Name)
	}

	// Edge name -> dep means name must start before dep. Only edges between two init containers
	// constrain the list order, since every init container already runs before every regular one.
	waitingOn := make(map[string]int, len(order))
	blocks := make(map[string][]string, len(order))
	for _, name := range order {
		for dep := range specContainers[name].Before {
			if _, ok := byName[dep]; !ok || dep == name {
				continue
			}
			blocks[name] = append(blocks[name], dep)
			waitingOn[dep]++
		}
	}

	// Kahn's algorithm, walking `order` each round so ties are broken by the original
	// alphabetical order instead of by map iteration order.
	sorted := make([]coreV1.Container, 0, len(initContainers))
	placed := make(map[string]bool, len(order))
	for len(sorted) < len(order) {
		progressed := false
		for _, name := range order {
			if placed[name] || waitingOn[name] > 0 {
				continue
			}
			placed[name] = true
			progressed = true
			sorted = append(sorted, byName[name])
			for _, dep := range blocks[name] {
				waitingOn[dep]--
			}
		}
		if !progressed {
			// Unreachable for a validated workload; keep every container rather than dropping any.
			for _, name := range order {
				if !placed[name] {
					sorted = append(sorted, byName[name])
				}
			}
			break
		}
	}
	return sorted
}

// buildPodAnnotations builds the annotations map for a pod by copying the workload annotations
// and removing any annotations scoped score-k8s.
func buildPodAnnotations(metadata map[string]interface{}) map[string]string {
	out := make(map[string]string)
	for _, s := range internal.ListAnnotations(metadata) {
		if v, ok := internal.FindAnnotation(metadata, s); ok && !strings.HasPrefix(s, internal.AnnotationPrefix) {
			out[s] = v
		}
	}
	out[internal.AnnotationPrefix+"workload-name"] = metadata["name"].(string)
	return out
}
