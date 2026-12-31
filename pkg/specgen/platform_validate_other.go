//go:build !hurd || remote

package specgen

func validatePlatformContainerSpec(_ *SpecGenerator) error {
	return nil
}

func validatePlatformPodSpec(_ *PodSpecGenerator) error {
	return nil
}
