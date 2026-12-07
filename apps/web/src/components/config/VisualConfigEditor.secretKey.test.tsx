import type * as ReactI18next from 'react-i18next';
import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { describe, expect, it, vi } from 'vitest';
import { DEFAULT_VISUAL_VALUES, type VisualConfigValues } from '@/types/visualConfig';
import { VisualConfigEditor } from './VisualConfigEditor';

vi.mock('react-i18next', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactI18next>();
  return {
    ...actual,
    useTranslation: () => ({ t: (key: string) => key }),
  };
});

vi.mock('@/hooks/useMediaQuery', () => ({
  useMediaQuery: () => false,
}));

vi.mock('@/components/common/PageTransitionLayer', () => ({
  usePageTransitionLayer: () => null,
}));

vi.mock('./VisualConfigEditorBlocks', () => ({
  ApiKeysCardEditor: () => null,
  PayloadFilterRulesEditor: () => null,
  PayloadRulesEditor: () => null,
  PluginStoreAuthEditor: () => null,
}));

Reflect.set(globalThis, 'IS_REACT_ACT_ENVIRONMENT', true);

const REPLACE_LABEL = 'config_management.visual.sections.remote.secret_key_replace';
const KEEP_LABEL = 'config_management.visual.sections.remote.secret_key_keep';
const CLEAR_LABEL = 'config_management.visual.sections.remote.secret_key_clear';

const apiKeyEditorProps = {
  onPersistApiKeyMutation: async () => [],
  onRefreshApiKeys: async () => [],
  onApiKeyOperationStart: () => undefined,
  onApiKeyOperationEnd: () => undefined,
};

const findSecretInput = (root: ReactTestInstance) =>
  root.findAllByType('input').find((input) => input.props.type === 'password');

const findButton = (root: ReactTestInstance, label: string) =>
  root
    .findAllByType('button')
    .find((button) =>
      button.findAllByType('span').some((span) => span.children.some((child) => child === label))
    );

const renderEditor = (
  onChange: (values: Partial<VisualConfigValues>) => void,
  overrides: Partial<VisualConfigValues> = {}
) => {
  let renderer: ReactTestRenderer;
  act(() => {
    renderer = create(
      <VisualConfigEditor
        {...apiKeyEditorProps}
        values={{
          ...DEFAULT_VISUAL_VALUES,
          rmAllowRemote: true,
          rmSecretKeyConfigured: true,
          ...overrides,
        }}
        onChange={onChange}
      />
    );
  });
  return renderer!;
};

describe('VisualConfigEditor management secret-key autofill guard', () => {
  it('requires an explicit replace action before the management secret input can change', () => {
    const onChange = vi.fn();
    const renderer = renderEditor(onChange);

    const initialInput = findSecretInput(renderer.root);
    expect(initialInput).toBeDefined();
    expect(initialInput?.props.disabled).toBe(true);
    expect(initialInput?.props.autoComplete).toBe('new-password');
    expect(initialInput?.props['data-1p-ignore']).toBe('true');
    expect(initialInput?.props['data-lpignore']).toBe('true');
    expect(JSON.stringify(renderer.toJSON())).toContain(
      'config_management.visual.sections.remote.secret_key_configured_hint'
    );
    act(() => initialInput?.props.onChange({ target: { value: 'unexpected-autofill' } }));
    expect(onChange).not.toHaveBeenCalled();

    const replaceButton = findButton(renderer.root, REPLACE_LABEL);
    const keepButton = findButton(renderer.root, KEEP_LABEL);
    const clearButton = findButton(renderer.root, CLEAR_LABEL);
    expect(replaceButton).toBeDefined();
    expect(replaceButton?.props.className).toContain('btn-secondary');
    expect(keepButton?.props.className).toContain('btn-secondary');
    expect(clearButton?.props.className).toContain('btn-danger');
    act(() => replaceButton?.props.onClick());
    expect(onChange).toHaveBeenLastCalledWith({
      rmSecretKey: '',
      rmSecretKeyAction: 'replace',
    });

    act(() => {
      renderer.update(
        <VisualConfigEditor
          {...apiKeyEditorProps}
          values={{
            ...DEFAULT_VISUAL_VALUES,
            rmAllowRemote: true,
            rmSecretKeyConfigured: true,
            rmSecretKeyAction: 'replace',
          }}
          onChange={onChange}
        />
      );
    });

    const enabledInput = findSecretInput(renderer.root);
    expect(enabledInput?.props.disabled).toBe(false);
    expect(JSON.stringify(renderer.toJSON())).toContain(
      'config_management.visual.sections.remote.secret_key_replace_pending'
    );
    act(() => enabledInput?.props.onChange({ target: { value: 'explicit replacement' } }));
    expect(onChange).toHaveBeenLastCalledWith({ rmSecretKey: 'explicit replacement' });

    act(() => renderer.unmount());
  });

  it('keeps keep and clear actions functional alongside explicit replace', () => {
    const onChange = vi.fn();
    const renderer = renderEditor(onChange, { rmSecretKeyAction: 'replace', rmSecretKey: 'draft' });

    const keepButton = findButton(renderer.root, KEEP_LABEL);
    expect(keepButton?.props.disabled).toBe(false);
    expect(keepButton?.props.className).toContain('btn-secondary');
    act(() => keepButton?.props.onClick());
    expect(onChange).toHaveBeenLastCalledWith({ rmSecretKey: '', rmSecretKeyAction: 'unchanged' });

    const clearButton = findButton(renderer.root, CLEAR_LABEL);
    expect(clearButton?.props.disabled).toBe(false);
    expect(clearButton?.props.className).toContain('btn-danger');
    act(() => clearButton?.props.onClick());
    expect(onChange).toHaveBeenLastCalledWith({ rmSecretKey: '', rmSecretKeyAction: 'clear' });

    act(() => renderer.unmount());
  });
});
