import { governanceText as g } from '../../i18n/governanceWorkspace';
import type { CreatePolicyRequest } from '../governanceApi';

export type PolicyPresetId = 'trial' | 'team_daily' | 'production_guard' | 'blank';

export interface PolicyPresetItem {
  id: PolicyPresetId;
  title: string;
  description: string;
  defaultName: string;
  request: Omit<CreatePolicyRequest, 'name'>;
}

const DAY_MS = 86_400_000;
const TEN_MB_BYTES = 10 * 1024 * 1024;

export function getPolicyPresets(lang: string): PolicyPresetItem[] {
  return [
    {
      id: 'trial',
      title: g(lang, 'uxPresetTrialName'),
      description: g(lang, 'uxPresetTrialDesc'),
      defaultName: g(lang, 'uxPresetTrialPolicyName'),
      request: {
        enforcement: 'observed',
        action: 'notify',
        rules: [
          {
            metric: 'request',
            enforcement: 'hard',
            action: 'reject',
            durability: 'crash_durable',
            limitValue: 100,
            window: { kind: 'rolling', durationMs: DAY_MS },
          },
        ],
        traffic: { rpm: 10 },
      },
    },
    {
      id: 'team_daily',
      title: g(lang, 'uxPresetTeamDailyName'),
      description: g(lang, 'uxPresetTeamDailyDesc'),
      defaultName: g(lang, 'uxPresetTeamDailyPolicyName'),
      request: {
        enforcement: 'observed',
        action: 'notify',
        rules: [
          {
            metric: 'cost',
            enforcement: 'observed',
            action: 'notify',
            durability: 'none',
            limitValue: 20_000_000,
            window: { kind: 'rolling', durationMs: DAY_MS },
          },
          {
            metric: 'token',
            enforcement: 'soft',
            action: 'reject',
            durability: 'none',
            limitValue: 100_000,
            window: { kind: 'rolling', durationMs: DAY_MS },
          },
        ],
        traffic: { rpm: 60 },
      },
    },
    {
      id: 'production_guard',
      title: g(lang, 'uxPresetProdGuardName'),
      description: g(lang, 'uxPresetProdGuardDesc'),
      defaultName: g(lang, 'uxPresetProdGuardPolicyName'),
      request: {
        enforcement: 'observed',
        action: 'notify',
        rules: [],
        traffic: {
          rpm: 120,
          burst: 20,
          maxConcurrent: 10,
          maxRequestBodyBytes: TEN_MB_BYTES,
        },
      },
    },
    {
      id: 'blank',
      title: g(lang, 'uxPresetBlankName'),
      description: g(lang, 'uxPresetBlankDesc'),
      defaultName: '',
      request: {
        enforcement: 'observed',
        action: 'notify',
        rules: [],
      },
    },
  ];
}
