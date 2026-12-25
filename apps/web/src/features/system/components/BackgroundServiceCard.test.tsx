import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  isValidBackgroundServiceStatus,
  type BackgroundServiceStatus,
} from '../backgroundServiceApi';
import { BackgroundServiceCard } from './BackgroundServiceCard';

(
  globalThis as typeof globalThis & { IS_REACT_ACT_ENVIRONMENT?: boolean }
).IS_REACT_ACT_ENVIRONMENT = true;

vi.mock('react-i18next', () => ({
  useTranslation: () => ({
    t: (key: string, opts?: Record<string, unknown>) =>
      typeof opts?.time === 'string' ? `${key}:${opts.time}` : key,
    i18n: { language: 'en' },
  }),
}));

function makeStatus(overrides: Partial<BackgroundServiceStatus> = {}): BackgroundServiceStatus {
  return {
    schema_version: 1,
    observed_at: '2026-12-24T12:00:00Z',
    authoritative_state: 'registered-enabled',
    registration_state: 'registered',
    autostart_policy: 'enabled',
    runtime_state: 'running',
    scope: 'system',
    service_manager: 'systemd',
    deployment_profile: 'native-linux-root',
    deployment_variant: 'native',
    runtime_mode: 'embedded',
    host_platform: 'linux/arm64',
    read_only: true,
    service_identifier: 'cpamp.service',
    os_details: {
      identifier: 'cpamp.service',
      load_state: 'loaded',
      active_state: 'active',
      sub_state: 'running',
      unit_file_state: 'enabled',
      fragment_path: '/etc/systemd/system/cpamp.service',
    },
    capabilities: {
      slot_update: { supported: true, reason: 'available' },
      cpa_update: { supported: true, reason: 'available' },
      service_status_read: {
        supported: true,
        read_only: true,
        scope: 'system',
        reason: 'available',
      },
      autostart_write: {
        supported: false,
        read_only: true,
        scope: 'system',
        reason: 'read_only_phase',
      },
      service_register: {
        supported: false,
        read_only: true,
        scope: 'system',
        reason: 'not_implemented',
      },
      service_takeover: {
        supported: false,
        read_only: true,
        scope: 'system',
        reason: 'not_implemented',
      },
    },
    manual_guidance: ['linux_use_systemctl_disable'],
    ...overrides,
  };
}

function collectText(node: ReactTestInstance): string {
  return node.children
    .map((child) => (typeof child === 'string' ? child : collectText(child)))
    .join('');
}

describe('BackgroundServiceCard', () => {
  let renderer: ReactTestRenderer | null = null;

  afterEach(async () => {
    if (renderer) {
      const target = renderer;
      renderer = null;
      await act(async () => {
        target.unmount();
      });
    }
  });

  const renderCard = async (element: React.ReactElement) => {
    await act(async () => {
      if (!renderer) {
        renderer = create(element);
      } else {
        renderer.update(element);
      }
    });
    return renderer!.root;
  };

  it('renders all 8 authoritative states faithfully without any write switch or toggle', async () => {
    const states = [
      'unknown',
      'unregistered',
      'registered-disabled',
      'registered-enabled',
      'transitioning',
      'conflict',
      'degraded',
      'externally-managed',
    ] as const;

    for (const state of states) {
      const root = await renderCard(
        <BackgroundServiceCard
          status={makeStatus({ authoritative_state: state })}
          loading={false}
          error=""
        />
      );
      const badge = root.findByProps({ 'data-testid': 'background-service-state-badge' });
      const readonlyBadge = root.findByProps({ 'data-testid': 'background-service-readonly-badge' });
      expect(collectText(badge)).toContain(`background_service.state.${state}`);
      expect(collectText(readonlyBadge)).toContain('background_service.read_only_badge');
      expect(root.findAll((node) => node.props.role === 'switch')).toHaveLength(0);
      expect(
        root.findAll((node) => node.type === 'input' && node.props.type === 'checkbox')
      ).toHaveLength(0);
    }
  });

  it('uses scope-aware autostart labels for system vs user scope', async () => {
    let root = await renderCard(
      <BackgroundServiceCard
        status={makeStatus({ scope: 'system', service_manager: 'systemd' })}
        loading={false}
        error=""
      />
    );
    expect(
      collectText(root.findByProps({ 'data-testid': 'background-service-autostart-label' }))
    ).toContain('background_service.autostart_label_system');

    root = await renderCard(
      <BackgroundServiceCard
        status={makeStatus({
          scope: 'user',
          service_manager: 'launchd',
          deployment_profile: 'native-darwin',
          host_platform: 'darwin/arm64',
          service_identifier: 'io.cpamp.native',
          os_details: {
            launchd_domain: 'gui/501',
            plist_path: '/Users/alice/Library/LaunchAgents/io.cpamp.native.plist',
            run_at_load: true,
            keep_alive: 'true',
          },
        })}
        loading={false}
        error=""
      />
    );
    expect(
      collectText(root.findByProps({ 'data-testid': 'background-service-autostart-label' }))
    ).toContain('background_service.autostart_label_user');
    expect(
      collectText(root.findByProps({ 'data-testid': 'background-service-os-qualifier' }))
    ).toContain('gui/501 · background_service.qualifier_keep_alive_true');
  });

  it('preserves non-boolean OS details and expands diagnostics & JNL-09 capabilities on demand', async () => {
    const root = await renderCard(
      <BackgroundServiceCard
        variant="section"
        status={makeStatus({
          authoritative_state: 'degraded',
          autostart_policy: 'masked',
          os_details: {
            identifier: 'cpamp.service',
            load_state: 'masked',
            active_state: 'inactive',
            sub_state: 'dead',
            unit_file_state: 'masked',
            fragment_path: '/etc/systemd/system/cpamp.service',
            drop_in_paths: ['/etc/systemd/system/cpamp.service.d/override.conf'],
            masked: true,
            notes: ['systemd_masked'],
          },
          manual_guidance: ['linux_unmask_unit_first'],
        })}
        loading={false}
        error=""
      />
    );

    expect(
      collectText(root.findByProps({ 'data-testid': 'background-service-policy-value' }))
    ).toContain('background_service.policy.masked');
    expect(
      collectText(root.findByProps({ 'data-testid': 'background-service-os-qualifier' }))
    ).toContain('systemd: masked');
    expect(
      root.findAllByProps({ 'data-testid': 'background-service-diagnostics-panel' })
    ).toHaveLength(0);

    const toggle = root.findByProps({ 'data-testid': 'background-service-diagnostics-toggle' });
    await act(async () => {
      toggle.props.onClick();
    });

    const panel = root.findByProps({ 'data-testid': 'background-service-diagnostics-panel' });
    const panelText = collectText(panel);
    expect(panelText).toContain('/etc/systemd/system/cpamp.service.d/override.conf');
    expect(panelText).toContain('background_service.capability.slot_update');
    expect(panelText).toContain('background_service.capability.cpa_update');
    expect(panelText).toContain('background_service.capability.service_status_read');
    expect(panelText).toContain('background_service.capability.autostart_write');
    expect(panelText).toContain('background_service.capability.service_register');
    expect(panelText).toContain('background_service.capability.service_takeover');
  });

  it('degrades gracefully when endpoint is unavailable and triggers onRefresh', async () => {
    const onRefresh = vi.fn();
    const root = await renderCard(
      <BackgroundServiceCard
        status={null}
        loading={false}
        error="Request failed with status code 404"
        onRefresh={onRefresh}
      />
    );

    expect(
      collectText(root.findByProps({ 'data-testid': 'background-service-unavailable' }))
    ).toContain('background_service.load_failed');

    const refreshBtn = root.findByProps({ 'data-testid': 'background-service-refresh-btn' });
    await act(async () => {
      refreshBtn.props.onClick();
    });
    expect(onRefresh).toHaveBeenCalledTimes(1);
  });

  it('surfaces stale warning on failed refresh while disabling refresh button during active refresh', async () => {
    const onRefresh = vi.fn();
    const root = await renderCard(
      <BackgroundServiceCard
        status={makeStatus()}
        loading={false}
        refreshing={true}
        error="network timeout"
        onRefresh={onRefresh}
      />
    );

    expect(
      collectText(root.findByProps({ 'data-testid': 'background-service-stale-warning' }))
    ).toContain('background_service.refresh_failed_stale');
    const refreshBtn = root.findByProps({ 'data-testid': 'background-service-refresh-btn' });
    expect(refreshBtn.props.disabled).toBe(true);
  });

  it('rejects malformed payloads lacking required fields, os_details arrays, or capability entries', () => {
    expect(isValidBackgroundServiceStatus(makeStatus())).toBe(true);
    expect(
      isValidBackgroundServiceStatus({
        schema_version: 1,
        authoritative_state: 'unknown',
        service_manager: 'systemd',
        capabilities: {},
      })
    ).toBe(false);
    expect(
      isValidBackgroundServiceStatus({
        ...makeStatus(),
        os_details: null,
      })
    ).toBe(false);
    expect(
      isValidBackgroundServiceStatus({
        ...makeStatus(),
        read_only: 'true',
      })
    ).toBe(false);
    expect(
      isValidBackgroundServiceStatus({
        ...makeStatus(),
        manual_guidance: 'not-an-array',
      })
    ).toBe(false);
    expect(
      isValidBackgroundServiceStatus({
        ...makeStatus(),
        os_details: {
          notes: 123,
        },
      })
    ).toBe(false);
  });
});
