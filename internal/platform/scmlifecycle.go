package platform

// SCMEffectiveMergeSQL returns the best known provider lifecycle independently
// of whether detailed revision, CI, or review evidence is current.
// alias is a trusted SQL identifier supplied by the caller.
func SCMEffectiveMergeSQL(alias string) string {
	return "CASE WHEN (" + scmUseDiscoveryLifecycleSQL(alias) + ") THEN (" + SCMDiscoveryMergeSQL(alias) +
		") ELSE COALESCE((" + SCMDetailMergeSQL(alias) + "),'unknown') END"
}

// SCMEffectiveMergeSourceSQL identifies the provider read that supports the
// effective lifecycle. A matching detail at the same provider time wins.
func SCMEffectiveMergeSourceSQL(alias string) string {
	return "CASE WHEN (" + scmUseDiscoveryLifecycleSQL(alias) + ") THEN 'discovery' WHEN (" +
		SCMDetailMergeSQL(alias) + ") IS NOT NULL THEN 'detail' ELSE 'unknown' END"
}

func scmUseDiscoveryLifecycleSQL(alias string) string {
	list, detail := SCMDiscoveryMergeSQL(alias), SCMDetailMergeSQL(alias)
	// A tied terminal state cannot be reopened by contradictory open evidence.
	// Prefer the list if both sources disagree on which terminal state applies.
	unknownDetail := "(" + detail + ") IS NULL"
	terminalDisagreement := "(" + list + ")<>'open' AND (" + list + ")<> (" + detail + ")"
	return "CASE (" + SCMDiscoveryLifecycleOrderSQL(alias) + ") WHEN 1 THEN 1 WHEN 0 THEN (" + unknownDetail +
		" OR (" + terminalDisagreement + ")) WHEN -1 THEN " + unknownDetail + " ELSE 0 END"
}
