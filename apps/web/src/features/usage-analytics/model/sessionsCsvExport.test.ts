import { describe, expect, it } from 'vitest';
import type { AnalyticsSessionsResponse } from '@/services/api/usageService';
import { buildSessionsCsvExport } from './csvExport';

describe('session CSV export', () => {
  it('exports only the current page with qualifications, sanitizing formulas and omitting references', () => {
    const metrics = { requests: 3, failed_requests: 1, total_tokens: 50, cost_usd: null, priced_requests: 1, cache_hit_rate: null };
    const page: AnalyticsSessionsResponse = {
      generated_at_ms: 10,
      window: { from_ms: 1, to_ms: 9 },
      coverage: { retained_requests: 5, attributed_requests: 3, is_truncated_by_retention: true, is_incomplete: true },
      summary: { active_roots: 1, unattributed_requests: 2, root_metrics: metrics, child_metrics: metrics, anomalies: {} },
      total: 2,
      rows: [{ ref: 'secret-ref', label: '=formula', first_ms: 2, last_ms: 8, child_count: 1, client_categories: ['client'], models: ['model'], own: metrics, inclusive: metrics, anomalies: [] }],
      next_cursor: 'secret-cursor',
    };
    const result = buildSessionsCsvExport(page, 2, 'cost', 'UTC');
    expect(result?.rowCount).toBe(1);
    expect(result?.content).toContain('truncated_by_retention,incomplete');
    expect(result?.content).toContain("true,true,'=formula");
    expect(result?.content).not.toContain('secret-ref');
    expect(result?.content).not.toContain('secret-cursor');
    expect(buildSessionsCsvExport({ ...page, rows: [] }, 1, 'recent', 'UTC')).toBeNull();
  });
});
