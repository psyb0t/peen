package testinfra

import (
	"context"
	"errors"

	"github.com/moby/moby/client"
	"github.com/psyb0t/ctxerrors"
)

const (
	// testinfraLabel marks every image and container this harness creates,
	// so a later run can remove what a killed run left behind.
	testinfraLabel      = "peen.testinfra"
	testinfraLabelValue = "integration"
)

func testinfraLabels() map[string]string {
	return map[string]string{testinfraLabel: testinfraLabelValue}
}

// removeStaleTestResources removes the containers and images an earlier run
// left behind when it ended without Teardown, after a test timeout, an
// interrupt, or a panic outside a test. The Make targets turn off the
// testcontainers reaper, so nothing else removes them. Only resources that
// carry testinfraLabel are touched, and only one integration suite runs at a
// time, so none of them belongs to a run still going.
func removeStaleTestResources(ctx context.Context) error {
	dockerClient, err := newDockerClient()
	if err != nil {
		return err
	}

	filters := client.Filters{}.Add("label",
		testinfraLabel+"="+testinfraLabelValue)

	return errors.Join(
		removeStaleContainers(ctx, dockerClient, filters),
		removeStaleImages(ctx, dockerClient, filters),
		closeDockerClient(dockerClient),
	)
}

func removeStaleContainers(
	ctx context.Context,
	dockerClient *client.Client,
	filters client.Filters,
) error {
	containers, err := dockerClient.ContainerList(ctx,
		client.ContainerListOptions{All: true, Filters: filters})
	if err != nil {
		return ctxerrors.Wrap(err, "list stale test containers")
	}

	var removeErr error

	for _, item := range containers.Items {
		_, err := dockerClient.ContainerRemove(ctx, item.ID,
			client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
		if err != nil {
			removeErr = errors.Join(removeErr, ctxerrors.Wrapf(err,
				"remove stale test container %s", item.ID))
		}
	}

	return removeErr
}

func removeStaleImages(
	ctx context.Context,
	dockerClient *client.Client,
	filters client.Filters,
) error {
	images, err := dockerClient.ImageList(ctx,
		client.ImageListOptions{Filters: filters})
	if err != nil {
		return ctxerrors.Wrap(err, "list stale test images")
	}

	var removeErr error

	for _, item := range images.Items {
		_, err := dockerClient.ImageRemove(ctx, item.ID,
			client.ImageRemoveOptions{Force: true})
		if err != nil {
			removeErr = errors.Join(removeErr, ctxerrors.Wrapf(err,
				"remove stale test image %s", item.ID))
		}
	}

	return removeErr
}
