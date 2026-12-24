import { describe, expect, it, vi } from 'vitest';
import en from '../locales/en.json';
import { flattenTranslationStrings } from '../messageContract';
import { encodeUtf8, sha256Hex } from './crypto';
import {
  createRegistryClient,
  normalizeRegistryBaseUrl,
  resolveSameOriginPackUrl,
} from './registryClient';
import { DEFAULT_REGISTRY_BASE_URL, type CatalogLanguageEntryV1 } from './types';

const ENGLISH_MESSAGES = flattenTranslationStrings(en).messages;
const SAMPLE_REVISION = `sha256:${'d'.repeat(64)}`;

async function buildPackArtifact(overrides: Record<string, unknown> = {}) {
  const pack = {
    schemaVersion: 1,
    messageContractVersion: 1,
    locale: 'ja-JP',
    nativeName: '日本語',
    direction: 'ltr',
    translations: {
      common: { save: '保存', cancel: 'キャンセル' },
    },
    ...overrides,
  };
  const body = `${JSON.stringify(pack)}\n`;
  const bytes = encodeUtf8(body);
  const sha256 = await sha256Hex(bytes);
  const entry: CatalogLanguageEntryV1 = {
    locale: String(pack.locale),
    nativeName: String(pack.nativeName),
    direction: pack.direction as 'ltr' | 'rtl',
    coverage: 0.0003,
    messageContractVersion: Number(pack.messageContractVersion),
    sourceRevision: SAMPLE_REVISION,
    artifact: `packs/${pack.locale}/${sha256}.json`,
    sha256,
    size: bytes.byteLength,
  };
  return { pack, body, bytes, sha256, entry };
}

describe('Community Registry Client URL boundaries', () => {
  it('enforces HTTPS base URLs without credentials, query, or fragment', () => {
    expect(normalizeRegistryBaseUrl(DEFAULT_REGISTRY_BASE_URL).toString()).toBe(
      'https://cpamp-hq.github.io/locales/'
    );
    expect(normalizeRegistryBaseUrl('https://cpamp-hq.github.io/locales').toString()).toBe(
      'https://cpamp-hq.github.io/locales/'
    );

    for (const invalid of [
      'http://cpamp-hq.github.io/locales/',
      'file:///etc/passwd',
      'https://user:pass@cpamp-hq.github.io/locales/',
      'https://cpamp-hq.github.io/locales/?q=1',
      'https://cpamp-hq.github.io/locales/#frag',
      'not-a-url',
    ]) {
      expect(() => normalizeRegistryBaseUrl(invalid), invalid).toThrow();
    }
  });

  it('allows only same-origin relative packs/<locale>/<sha256>.json paths', () => {
    const base = normalizeRegistryBaseUrl(DEFAULT_REGISTRY_BASE_URL);
    const sha = 'a'.repeat(64);
    const ok = resolveSameOriginPackUrl(base, `packs/zh-TW/${sha}.json`, {
      locale: 'zh-TW',
      sha256: sha,
    });
    expect(ok.toString()).toBe(`https://cpamp-hq.github.io/locales/packs/zh-TW/${sha}.json`);

    for (const badPath of [
      `https://evil.example/packs/zh-TW/${sha}.json`,
      `http://cpamp-hq.github.io/locales/packs/zh-TW/${sha}.json`,
      `//evil.example/packs/zh-TW/${sha}.json`,
      `/packs/zh-TW/${sha}.json`,
      `../other/packs/zh-TW/${sha}.json`,
      `packs/zh-TW/../../${sha}.json`,
      `packs/%2e%2e/${sha}.json`,
      `packs\\zh-TW\\${sha}.json`,
      `packs/zh-TW/${sha}.json?token=1`,
      `packs/zh-TW/${sha}.json#top`,
      `packs/ru/${sha}.json`,
      `packs/zh-TW/${'b'.repeat(64)}.json`,
    ]) {
      expect(
        () => resolveSameOriginPackUrl(base, badPath, { locale: 'zh-TW', sha256: sha }),
        badPath
      ).toThrow();
    }
  });
});

describe('Community Registry Client fetchCatalog & downloadLanguagePack', () => {
  it('fetches and validates catalog-v1 and downloads SHA-256 verified language packs', async () => {
    const artifact = await buildPackArtifact();
    const catalogPayload = {
      schemaVersion: 1,
      messageContractVersion: 1,
      sourceRevision: SAMPLE_REVISION,
      languages: [artifact.entry],
    };

    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      expect(init?.redirect).toBe('error');
      if (url === 'https://cpamp-hq.github.io/locales/catalog.json') {
        return new Response(JSON.stringify(catalogPayload), { status: 200 });
      }
      if (url === `https://cpamp-hq.github.io/locales/${artifact.entry.artifact}`) {
        return new Response(artifact.body, { status: 200 });
      }
      return new Response('not found', { status: 404 });
    });

    const client = createRegistryClient({
      fetch: fetchMock as unknown as typeof fetch,
      loadEnglishBaseline: async () => ENGLISH_MESSAGES,
    });

    const catalogRes = await client.fetchCatalog();
    expect(catalogRes.ok).toBe(true);
    if (!catalogRes.ok) return;
    expect(catalogRes.catalog.languages).toHaveLength(1);

    const downloadRes = await client.downloadLanguagePack(catalogRes.catalog.languages[0]);
    expect(downloadRes.ok).toBe(true);
    if (!downloadRes.ok) return;
    expect(downloadRes.pack.locale).toBe('ja-JP');
    expect(downloadRes.sha256).toBe(artifact.sha256);
    expect(downloadRes.size).toBe(artifact.bytes.byteLength);
    expect((downloadRes.pack.translations.common as Record<string, string>).save).toBe('保存');
  });

  it('rejects SHA-256 mismatch, size mismatch, cross-origin response URLs, and invalid packs', async () => {
    const artifact = await buildPackArtifact();

    // 1. Tampered payload of exact same byte length -> sha256_mismatch
    const tamperedBody = artifact.body.replace('保存', '改竄');
    expect(encodeUtf8(tamperedBody).byteLength).toBe(artifact.bytes.byteLength);
    const shaClient = createRegistryClient({
      fetch: (async () => new Response(tamperedBody, { status: 200 })) as unknown as typeof fetch,
      loadEnglishBaseline: async () => ENGLISH_MESSAGES,
    });
    const shaRes = await shaClient.downloadLanguagePack(artifact.entry);
    expect(shaRes.ok).toBe(false);
    if (!shaRes.ok) {
      expect(shaRes.code).toBe('sha256_mismatch');
    }

    // 2. Byte size mismatch
    const sizeClient = createRegistryClient({
      fetch: (async () => new Response(`${artifact.body} `, { status: 200 })) as unknown as typeof fetch,
      loadEnglishBaseline: async () => ENGLISH_MESSAGES,
    });
    const sizeRes = await sizeClient.downloadLanguagePack(artifact.entry);
    expect(sizeRes.ok).toBe(false);
    if (!sizeRes.ok) {
      expect(sizeRes.code).toBe('size_mismatch');
    }

    // 3. Cross-origin response.url (even if custom fetch ignored redirect: 'error')
    const crossOriginResp = new Response(artifact.body, { status: 200 });
    Object.defineProperty(crossOriginResp, 'url', {
      value: 'https://evil.example/locales/packs/ja-JP/x.json',
    });
    const crossOriginClient = createRegistryClient({
      fetch: (async () => crossOriginResp) as unknown as typeof fetch,
      loadEnglishBaseline: async () => ENGLISH_MESSAGES,
    });
    const crossRes = await crossOriginClient.downloadLanguagePack(artifact.entry);
    expect(crossRes.ok).toBe(false);
    if (!crossRes.ok) {
      expect(crossRes.code).toBe('cross_origin_response');
    }

    // 4. Valid SHA-256 over a pack with invalid placeholder -> validation_failed
    const invalidPackArtifact = await buildPackArtifact({
      translations: {
        oauth_model_alias: { delete_alias_confirm: '<code>{{wrong}}</code>' },
      },
    });
    const invalidPackClient = createRegistryClient({
      fetch: (async () => new Response(invalidPackArtifact.body, { status: 200 })) as unknown as typeof fetch,
      loadEnglishBaseline: async () => ENGLISH_MESSAGES,
    });
    const invalidRes = await invalidPackClient.downloadLanguagePack(invalidPackArtifact.entry);
    expect(invalidRes.ok).toBe(false);
    if (!invalidRes.ok) {
      expect(invalidRes.code).toBe('validation_failed');
    }
  });

  it('handles HTTP errors, network failures, timeouts, and AbortSignal cleanly', async () => {
    const artifact = await buildPackArtifact();

    // HTTP 503
    const httpClient = createRegistryClient({
      fetch: (async () => new Response('down', { status: 503 })) as unknown as typeof fetch,
      loadEnglishBaseline: async () => ENGLISH_MESSAGES,
    });
    const httpRes = await httpClient.fetchCatalog();
    expect(httpRes).toMatchObject({ ok: false, code: 'http_error', status: 503 });

    // Network throw
    const netClient = createRegistryClient({
      fetch: (async () => {
        throw new TypeError('Failed to fetch');
      }) as unknown as typeof fetch,
      loadEnglishBaseline: async () => ENGLISH_MESSAGES,
    });
    expect(await netClient.fetchCatalog()).toMatchObject({ ok: false, code: 'network_error' });

    // Timeout
    const hangingFetch = vi.fn(
      (_url: RequestInfo | URL, init?: RequestInit) =>
        new Promise<Response>((_resolve, reject) => {
          init?.signal?.addEventListener('abort', () => {
            const err = new Error('Aborted');
            err.name = 'AbortError';
            reject(err);
          });
        })
    );
    const timeoutClient = createRegistryClient({
      fetch: hangingFetch as unknown as typeof fetch,
      timeoutMs: 25,
      loadEnglishBaseline: async () => ENGLISH_MESSAGES,
    });
    expect(await timeoutClient.fetchCatalog()).toMatchObject({ ok: false, code: 'timeout' });

    // Caller AbortSignal
    const controller = new AbortController();
    const abortClient = createRegistryClient({
      fetch: hangingFetch as unknown as typeof fetch,
      timeoutMs: 5000,
      loadEnglishBaseline: async () => ENGLISH_MESSAGES,
    });
    const pending = abortClient.downloadLanguagePack(artifact.entry, { signal: controller.signal });
    controller.abort();
    expect(await pending).toMatchObject({ ok: false, code: 'aborted' });

    // Abort after fetch resolved (while baseline is still loading) must still abort cleanly
    const lateController = new AbortController();
    let resolveBaseline!: (value: ReadonlyMap<string, string>) => void;
    const slowBaseline = new Promise<ReadonlyMap<string, string>>((resolve) => {
      resolveBaseline = resolve;
    });
    const lateAbortClient = createRegistryClient({
      fetch: (async () => new Response(artifact.body, { status: 200 })) as unknown as typeof fetch,
      timeoutMs: 5000,
      loadEnglishBaseline: () => slowBaseline,
    });
    const latePending = lateAbortClient.downloadLanguagePack(artifact.entry, {
      signal: lateController.signal,
    });
    await Promise.resolve();
    lateController.abort();
    expect(await latePending).toMatchObject({ ok: false, code: 'aborted' });
    resolveBaseline(ENGLISH_MESSAGES);
  });
});
