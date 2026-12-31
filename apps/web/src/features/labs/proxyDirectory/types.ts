export type ProxyScheme = 'http' | 'https' | 'socks5' | 'socks5h';

export interface ProxyDirectoryItem {
  readonly id: string;
  readonly name: string;
  readonly display_url: string;
  readonly scheme: ProxyScheme;
  readonly host: string;
  readonly port: number;
  readonly has_credentials: boolean;
  readonly global_compatible: boolean;
  readonly enabled: boolean;
  readonly tags: string[];
  readonly note: string;
  readonly fallback_group: string;
  readonly updated_at_ms: number;
}

export interface ProxyDirectorySnapshot {
  readonly revision: number;
  readonly items: ProxyDirectoryItem[];
}

export interface ProxyDirectoryInput {
  name: string;
  proxy_url: string;
  enabled: boolean;
  tags: string[];
  note: string;
  fallback_group: string;
  expected_revision: number;
  clear_credentials?: boolean;
}

export interface ProxyProbeResult {
  readonly reachable: boolean;
  readonly latency_ms: number;
  readonly error_code: string;
  readonly tested_at_ms: number;
}

export interface ProxyDirectoryApi {
  list(): Promise<ProxyDirectorySnapshot>;
  create(input: ProxyDirectoryInput): Promise<ProxyDirectorySnapshot>;
  update(id: string, input: ProxyDirectoryInput): Promise<ProxyDirectorySnapshot>;
  remove(id: string, expectedRevision: number): Promise<ProxyDirectorySnapshot>;
  resolve(id: string): Promise<string>;
  test(id: string): Promise<ProxyProbeResult>;
}

export interface ProxyUrlComboboxProps {
  value: string;
  onChange(value: string): void;
  placeholder?: string;
  disabled?: boolean;
  allowCredentials: boolean;
  allowEmptyGlobalFallback: boolean;
  allowDirect?: boolean;
  label?: string;
  helperText?: string;
  error?: string;
}
