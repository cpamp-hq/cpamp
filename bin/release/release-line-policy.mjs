import { parseVersion } from './update-contract.mjs';

// Release-line policy only. Artifact/platform qualification and actual live
// publication gates remain with the existing update/release contracts.
// Keep the planned RC/stable route expressible without opening that gate.
export function v2ReleaseLinePolicy(tag) {
  const version = parseVersion(tag);
  if (typeof tag !== 'string' || !tag.startsWith('v') || tag.includes('+') ||
      version.core[0] !== '2' || !['beta', 'rc', 'stable'].includes(version.stage)) {
    throw new Error('Expected a canonical v2 release tag');
  }
  const stage = version.stage;
  const stable = stage === 'stable';
  return {
    stage,
    channel: stage,
    sourceRef: stage === 'beta' ? 'origin/v2' : 'origin/main',
    prerelease: !stable,
    mayAdvanceGlobalStable: stable,
    // Exact OCI tags are release identity; floating aliases are a later
    // promotion step, never a substitute for digest/provenance validation.
    exactTags: { slim: tag.slice(1), full: tag.slice(1) + '-full' },
    aliases: stable
      ? { slim: ['latest', 'slim', '2', version.core.slice(0, 2).join('.')], full: ['full'] }
      : stage === 'beta'
        ? { slim: ['beta'], full: ['beta-full'] }
        : { slim: [], full: [] }, // RC index/precise OCI only until aliases are explicitly agreed.
  };
}

export function assertV2ReleaseSource(tag, sourceRef) {
  const policy = v2ReleaseLinePolicy(tag);
  // Do not let a caller select an arbitrary ref that happens to share a SHA.
  if (sourceRef !== policy.sourceRef &&
      sourceRef !== 'refs/remotes/' + policy.sourceRef) {
    throw new Error('Invalid v2 release source: expected ' + policy.sourceRef);
  }
  return sourceRef;
}
