package policy

func armEffortOrSidecarEffort(armEffort, sidecarEffort string) string {
	if armEffort != "" {
		return armEffort
	}
	return sidecarEffort
}
