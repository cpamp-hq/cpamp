import { describe, expect, it } from 'vitest';
import {
  v2ReleaseLinePolicy,
  v2ChannelSourcePolicy,
  assertV2ReleaseSource,
  assertV2ChannelRecoveryAllowed,
} from '../bin/release/release-line-policy.mjs';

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

  it('enforces v2 channel source refs and keeps live RC/Stable recovery fail-closed', () => {
    expect(v2ChannelSourcePolicy('beta')).toEqual({
      channel: 'beta',
      sourceRef: 'origin/v2',
      dispatchRef: 'refs/heads/v2',
      livePublishEnabled: true,
      mayAdvanceGlobalStable: false,
      advancesStableVersionTxt: false,
      advancesGithubLatest: false,
    });
    expect(v2ChannelSourcePolicy('rc')).toEqual({
      channel: 'rc',
      sourceRef: 'origin/main',
      dispatchRef: 'refs/heads/main',
      livePublishEnabled: false,
      mayAdvanceGlobalStable: false,
      advancesStableVersionTxt: false,
      advancesGithubLatest: false,
    });
    expect(v2ChannelSourcePolicy('stable')).toEqual({
      channel: 'stable',
      sourceRef: 'origin/main',
      dispatchRef: 'refs/heads/main',
      livePublishEnabled: false,
      mayAdvanceGlobalStable: true,
      advancesStableVersionTxt: true,
      advancesGithubLatest: true,
    });
    for (const bad of ['', 'alpha', 'latest', 'preview']) {
      expect(() => v2ChannelSourcePolicy(bad)).toThrow(/Unsupported v2 release channel/);
    }

    // Beta allows both live and dry-run from refs/heads/v2 only.
    expect(
      assertV2ChannelRecoveryAllowed({ channel: 'beta', eventRef: 'refs/heads/v2', dryRun: false })
    ).toMatchObject({ channel: 'beta', sourceRef: 'origin/v2', livePublishEnabled: true });
    expect(
      assertV2ChannelRecoveryAllowed({ channel: 'beta', eventRef: 'refs/heads/v2', dryRun: true })
    ).toMatchObject({ channel: 'beta', sourceRef: 'origin/v2' });
    expect(() =>
      assertV2ChannelRecoveryAllowed({ channel: 'beta', eventRef: 'refs/heads/main', dryRun: true })
    ).toThrow(/requires refs\/heads\/v2/);

    // RC and Stable require refs/heads/main AND dryRun=true until GA-02 live gate unlock.
    for (const channel of ['rc', 'stable']) {
      expect(
        assertV2ChannelRecoveryAllowed({ channel, eventRef: 'refs/heads/main', dryRun: true })
      ).toMatchObject({ channel, sourceRef: 'origin/main', livePublishEnabled: false });
      expect(() =>
        assertV2ChannelRecoveryAllowed({ channel, eventRef: 'refs/heads/main', dryRun: false })
      ).toThrow(/fail-closed until GA-02 live gate unlock/);
      expect(() =>
        assertV2ChannelRecoveryAllowed({ channel, eventRef: 'refs/heads/v2', dryRun: true })
      ).toThrow(/requires refs\/heads\/main/);
    }
    expect(() =>
      assertV2ChannelRecoveryAllowed({ channel: 'beta', eventRef: 'refs/heads/v2', dryRun: 'true' })
    ).toThrow(TypeError);
  });
});
