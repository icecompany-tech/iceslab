type SquadRef = { groupId: string };

/** A squad must grant the profile, the host and the chain-only entry together. */
export function selectBindingHosts<H extends { groupHosts: readonly SquadRef[] }>(
  hosts: readonly H[],
  profileGrants: readonly SquadRef[],
  narrowedSquads: ReadonlySet<string>,
  switchedOff: ReadonlyMap<string, ReadonlySet<string>>,
  entryKey: string,
) {
  const unrestricted = new Set<string>();
  const narrowed = new Set<string>();
  for (const { groupId } of profileGrants) {
    if (switchedOff.get(groupId)?.has(entryKey)) continue;
    if (narrowedSquads.has(groupId)) narrowed.add(groupId);
    else unrestricted.add(groupId);
  }

  const grantingSquads = new Set<string>();
  const selected = hosts.filter((host) => {
    let visible = unrestricted.size > 0;
    for (const { groupId } of host.groupHosts) {
      if (narrowed.has(groupId)) {
        grantingSquads.add(groupId);
        visible = true;
      }
    }
    return visible;
  });
  if (selected.length > 0) {
    for (const groupId of unrestricted) grantingSquads.add(groupId);
  }
  return { hosts: selected, grantingSquads };
}
