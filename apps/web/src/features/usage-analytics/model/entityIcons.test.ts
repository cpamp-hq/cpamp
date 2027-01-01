import { describe, expect, it } from 'vitest';
import { resolveAnalyticsEntityIcon, resolveSessionClientIcon } from './entityIcons';

describe('resolveAnalyticsEntityIcon', () => {
  it('differentiates provider gateways from model families by context kind', () => {
    const azureProvider = resolveAnalyticsEntityIcon(['azure-openai'], 'light', 'provider');
    const openaiModelLight = resolveAnalyticsEntityIcon(['gpt-5.2'], 'light', 'model');
    const openaiModelDark = resolveAnalyticsEntityIcon(['gpt-5.2'], 'dark', 'model');

    expect(azureProvider).toBeTruthy();
    expect(openaiModelLight).toBeTruthy();
    expect(openaiModelDark).toBeTruthy();
    expect(azureProvider).not.toBe(openaiModelLight);
    expect(openaiModelLight).not.toBe(openaiModelDark);
  });

  it('covers major gateways, models, and coding clients with light/dark variants', () => {
    const openrouterLight = resolveAnalyticsEntityIcon(['openrouter'], 'light', 'provider');
    const openrouterDark = resolveAnalyticsEntityIcon(['openrouter'], 'dark', 'provider');
    expect(openrouterLight).toBeTruthy();
    expect(openrouterDark).toBeTruthy();
    expect(openrouterLight).not.toBe(openrouterDark);

    expect(resolveAnalyticsEntityIcon(['bedrock'], 'light', 'provider')).toBeTruthy();
    expect(resolveAnalyticsEntityIcon(['vertex'], 'light', 'provider')).toBeTruthy();
    expect(resolveAnalyticsEntityIcon(['anthropic'], 'light', 'provider')).toBeTruthy();
    expect(resolveAnalyticsEntityIcon(['mistral-large'], 'light', 'model')).toBeTruthy();
    expect(resolveAnalyticsEntityIcon(['doubao-pro-32k'], 'light', 'model')).toBeTruthy();
    expect(resolveAnalyticsEntityIcon(['qwen-max'], 'light', 'model')).toBeTruthy();
    expect(resolveAnalyticsEntityIcon(['deepseek-r1'], 'light', 'model')).toBeTruthy();
    expect(resolveAnalyticsEntityIcon(['claude-code'], 'light', 'client')).toBeTruthy();
    expect(resolveAnalyticsEntityIcon(['cursor'], 'dark', 'client')).toBeTruthy();
    expect(resolveAnalyticsEntityIcon(['completely-unknown-vendor'], 'light', 'model')).toBeNull();
    expect(resolveAnalyticsEntityIcon(['cursor-custom'], 'light', 'model')).toBeNull();
    expect(resolveAnalyticsEntityIcon(['api-server'], 'light', 'client')).toBeNull();
  });
});

describe('resolveSessionClientIcon', () => {
  it('uses the client theme variant and never substitutes a model or gateway brand', () => {
    const cursorLight = resolveSessionClientIcon(['cursor'], 'light');
    expect(cursorLight).toBe(resolveAnalyticsEntityIcon(['cursor'], 'light', 'client'));
    expect(resolveSessionClientIcon(['cursor'], 'dark')).not.toBe(cursorLight);
    expect(resolveSessionClientIcon(['gemini-2.5-pro'], 'light')).toBeNull();
    expect(resolveSessionClientIcon(['openrouter'], 'light')).toBeNull();
  });

  it('uses a neutral identity when client categories are absent or mixed', () => {
    expect(resolveSessionClientIcon([], 'light')).toBeNull();
    expect(resolveSessionClientIcon(['unknown'], 'light')).toBeNull();
    expect(resolveSessionClientIcon(['codex', 'cursor'], 'light')).toBeNull();
    expect(resolveSessionClientIcon(['codex-cli', 'unknown'], 'light')).toBeNull();
  });

  it('covers canonical and ecosystem clients with distinct branding and theme variants', () => {
    const omp = resolveSessionClientIcon(['omp'], 'light');
    const workbuddy = resolveSessionClientIcon(['workbuddy'], 'light');
    const codebuddy = resolveSessionClientIcon(['codebuddy'], 'light');
    const claudeCode = resolveSessionClientIcon(['claude-code'], 'light');
    const geminiCli = resolveSessionClientIcon(['gemini-cli'], 'light');
    expect(omp).toBeTruthy();
    expect(workbuddy).toBeTruthy();
    expect(codebuddy).toBeTruthy();
    expect(workbuddy).not.toBe(codebuddy);
    expect(claudeCode).toBeTruthy();
    expect(geminiCli).toBeTruthy();

    for (const cat of [
      'codex-cli',
      'cherry-studio',
      'opencode',
      'cursor',
      'cline',
      'windsurf',
      'vscode',
      'aider',
      'continue',
      'sdk-python',
      'sdk-js',
      'sdk-go',
      'zed',
      'amp',
      'goose',
      'kilo-code',
      'openhands',
      'qoder',
      'lobe-chat',
      'dify',
      'openclaw',
      'deepseek-harness',
      'pi',
    ]) {
      expect(resolveSessionClientIcon([cat], 'light')).toBeTruthy();
    }

    expect(resolveSessionClientIcon(['qoder'], 'dark')).not.toBe(resolveSessionClientIcon(['qoder'], 'light'));
    expect(resolveSessionClientIcon(['zed'], 'dark')).not.toBe(resolveSessionClientIcon(['zed'], 'light'));
    expect(resolveSessionClientIcon(['continue'], 'dark')).not.toBe(resolveSessionClientIcon(['continue'], 'light'));
    expect(resolveSessionClientIcon(['aider'], 'dark')).not.toBe(resolveSessionClientIcon(['aider'], 'light'));
    expect(resolveSessionClientIcon(['browser'], 'light')).toBeNull();
    expect(resolveSessionClientIcon(['cli-http'], 'light')).toBeNull();
    expect(resolveSessionClientIcon(['other'], 'light')).toBeNull();
  });
});
