import { describe, expect, it } from 'vitest';
import { v2ReleaseLinePolicy, assertV2ReleaseSource } from '../bin/release/release-line-policy.mjs';

describe('v2 release-line policy (not a live publication grant)', () => {
  it.each([
    ['v2.0.0-beta.5', 'beta', 'origin/v2', true, false],
    ['v2.0.0-rc.1', 'rc', 'origin/main', true, false],
    ['v2.0.0', 'stable', 'origin/main', false, true],
    ['v2.1.3', 'stable', 'origin/main', false, true],
  ])('classifies %s', (tag, stage, sourceRef, prerelease, mayAdvanceGlobalStable) => {
    const policy = v2ReleaseLinePolicy(tag);
    expect(policy).toMatchObject({ stage, channel: stage, sourceRef, prerelease, mayAdvanceGlobalStable });
    expect(policy.exactTags).toEqual({ slim: tag.slice(1), full: tag.slice(1) + '-full' });
    expect(assertV2ReleaseSource(tag, sourceRef)).toBe(sourceRef);
    expect(assertV2ReleaseSource(tag, 'refs/remotes/' + sourceRef)).toBe('refs/remotes/' + sourceRef);
    for (const wrong of ['origin/dev', 'HEAD', 'refs/heads/v2', 'refs/heads/main',
      sourceRef === 'origin/main' ? 'origin/v2' : 'origin/main']) {
      expect(() => assertV2ReleaseSource(tag, wrong)).toThrow('Invalid v2 release source');
    }
  });
  it('limits floating OCI destinations to the approved stage and freezes preview', () => {
    expect(v2ReleaseLinePolicy('v2.0.0-beta.5').aliases).toEqual({ slim: ['beta'], full: ['beta-full'] });
    expect(v2ReleaseLinePolicy('v2.0.0-rc.1').aliases).toEqual({ slim: [], full: [] });
    expect(v2ReleaseLinePolicy('v2.1.3').aliases).toEqual({ slim: ['latest', 'slim', '2', '2.1'], full: ['full'] });
  });
  it.each(['v1.14.12', 'v3.0.0', '2.0.0', 'v2.0.0+build', 'v2.0.0-alpha.1',
    'v2.0.0-beta.01', 'v2.0.0-rc', 'v2.0.0-rc.1.extra', 'v2.00.0'])(
    'rejects noncanonical or unsupported release %s', (tag) => {
      expect(() => v2ReleaseLinePolicy(tag)).toThrow();
    }
  );
});
