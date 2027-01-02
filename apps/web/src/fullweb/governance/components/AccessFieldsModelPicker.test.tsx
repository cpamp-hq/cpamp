import { useState } from 'react';
import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';

function readText(node: ReactTestInstance | string | number | null | undefined): string {
  if (node === null || node === undefined) return '';
  if (typeof node === 'string' || typeof node === 'number') return String(node);
  return node.children.map((child) => readText(child as ReactTestInstance | string)).join(' ');
}
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { ModelInfo } from '@/utils/models';
import {
  createEmptyPolicyDraft,
  type ModelAccessDraft,
} from '../governanceModel';
import { AccessFields } from './AccessFields';

const SAMPLE_MODELS: ModelInfo[] = [
  { name: 'gpt-5.3-codex' },
  { name: 'gpt-4.1' },
  { name: 'o4-mini' },
  { name: 'claude-opus-4-6' },
  { name: 'gemini-2.5-pro' },
  { name: 'gemini-2.5-flash' },
  { name: 'deepseek-r1' },
];

function Harness({
  initialModels = [],
  gatewayModels = SAMPLE_MODELS,
  gatewayModelsError = null,
  onRefresh,
}: {
  initialModels?: string[];
  gatewayModels?: ModelInfo[];
  gatewayModelsError?: string | null;
  onRefresh?: () => void;
}) {
  const empty = createEmptyPolicyDraft();
  const [modelAccess, setModelAccess] = useState<ModelAccessDraft>({
    ...empty.modelAccess,
    enabled: true,
    models: initialModels,
  });
  return (
    <AccessFields
      lang="zh-CN"
      modelAccess={modelAccess}
      onModelAccessChange={setModelAccess}
      gatewayModels={gatewayModels}
      gatewayModelsError={gatewayModelsError}
      onRefreshGatewayModels={onRefresh}
      ipAccess={empty.ipAccess}
      onIpAccessChange={() => {}}
      endpointAccess={empty.endpointAccess}
      onEndpointAccessChange={() => {}}
      scheduleAccess={empty.scheduleAccess}
      onScheduleAccessChange={() => {}}
    />
  );
}

describe('AccessFields gateway model picker', () => {
  let renderer: ReactTestRenderer | null = null;

  afterEach(() => {
    if (renderer) {
      act(() => {
        renderer?.unmount();
      });
      renderer = null;
    }
  });

  it('groups live gateway models by family, supports group filter and one-click group select while preserving custom prefixes', () => {
    act(() => {
      renderer = create(<Harness initialModels={['claude-*']} />);
    });

    // Family group tabs exist for GPT, Claude, Gemini, DeepSeek
    const gptTab = renderer!.root.findByProps({ 'data-testid': 'model-group-tab-gpt' });
    const geminiTab = renderer!.root.findByProps({ 'data-testid': 'model-group-tab-gemini' });
    expect(gptTab).toBeTruthy();
    expect(geminiTab).toBeTruthy();

    // Filter to Gemini group only
    act(() => {
      geminiTab.props.onClick();
    });
    expect(
      renderer!.root.findAllByProps({ 'data-testid': 'model-group-section-gemini' }).length
    ).toBe(1);
    expect(
      renderer!.root.findAllByProps({ 'data-testid': 'model-group-section-gpt' }).length
    ).toBe(0);

    // Toggle individual Gemini model
    const geminiProBtn = renderer!.root.findByProps({
      'data-testid': 'gateway-model-opt-gemini-2.5-pro',
    });
    act(() => {
      geminiProBtn.props.onClick();
    });
    const selectedText = readText(
      renderer!.root.findByProps({ 'data-testid': 'selected-models-list' })
    );
    expect(selectedText).toContain('claude-*');
    expect(selectedText).toContain('gemini-2.5-pro');

    // Switch to GPT tab and select whole GPT group in one click
    act(() => {
      gptTab.props.onClick();
    });
    const gptToggle = renderer!.root.findByProps({ 'data-testid': 'model-group-toggle-gpt' });
    act(() => {
      gptToggle.props.onClick();
    });
    const afterSelectAll = readText(
      renderer!.root.findByProps({ 'data-testid': 'selected-models-list' })
    );
    expect(afterSelectAll).toContain('gpt-5.3-codex');
    expect(afterSelectAll).toContain('gpt-4.1');
    expect(afterSelectAll).toContain('o4-mini');
    expect(afterSelectAll).toContain('claude-*');

    // Click again to clear GPT group without removing custom prefix or Gemini selection
    act(() => {
      renderer!.root.findByProps({ 'data-testid': 'model-group-toggle-gpt' }).props.onClick();
    });
    const afterClearGpt = readText(
      renderer!.root.findByProps({ 'data-testid': 'selected-models-list' })
    );
    expect(afterClearGpt).not.toContain('gpt-5.3-codex');
    expect(afterClearGpt).not.toContain('o4-mini');
    expect(afterClearGpt).toContain('claude-*');
    expect(afterClearGpt).toContain('gemini-2.5-pro');
  });

  it('shows inline retry notice when live gateway model fetch fails without blocking manual entry', () => {
    const onRefresh = vi.fn();
    act(() => {
      renderer = create(
        <Harness
          gatewayModels={[]}
          gatewayModelsError="暂无法获取当前网关模型列表"
          onRefresh={onRefresh}
        />
      );
    });

    const picker = renderer!.root.findByProps({ 'data-testid': 'gateway-model-picker' });
    expect(readText(picker)).toContain('暂无法获取当前网关模型列表');

    const retryBtn = picker.findAllByType('button').find((b) => readText(b).includes('重试'));
    expect(retryBtn).toBeTruthy();
    act(() => {
      retryBtn!.props.onClick();
    });
    expect(onRefresh).toHaveBeenCalledTimes(1);
  });

  it('marks retained gateway models as stale with inline retry when a subsequent refresh fails', () => {
    const onRefresh = vi.fn();
    act(() => {
      renderer = create(
        <Harness
          gatewayModels={SAMPLE_MODELS}
          gatewayModelsError="网络超时"
          onRefresh={onRefresh}
        />
      );
    });

    const staleBanner = renderer!.root.findByProps({
      'data-testid': 'gateway-models-stale-notice',
    });
    expect(readText(staleBanner)).toContain('网络超时');
    expect(
      renderer!.root.findByProps({ 'data-testid': 'gateway-model-opt-gpt-5.3-codex' })
    ).toBeTruthy();

    const retryBtn = staleBanner.findAllByType('button').find((b) => readText(b).includes('重试'));
    expect(retryBtn).toBeTruthy();
    act(() => {
      retryBtn!.props.onClick();
    });
    expect(onRefresh).toHaveBeenCalledTimes(1);
  });
});
