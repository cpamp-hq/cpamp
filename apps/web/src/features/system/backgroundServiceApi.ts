import axios from 'axios';
import { normalizeUsageServiceBase } from '@/services/api/usageService';
import { withSameOriginEdgeAuthAxiosConfig } from '@/utils/edgeAuthCookies';

export type AuthoritativeServiceState =
  | 'unknown'
  | 'unregistered'
  | 'registered-disabled'
  | 'registered-enabled'
  | 'transitioning'
  | 'conflict'
  | 'degraded'
  | 'externally-managed';

export type RegistrationState =
  | 'registered'
  | 'unregistered'
  | 'externally-managed'
  | 'conflict'
  | 'unknown';

export type AutostartPolicy =
  | 'enabled'
  | 'disabled'
  | 'static'
  | 'masked'
  | 'runtime-only'
  | 'indirect'
  | 'generated'
  | 'delayed'
  | 'demand'
  | 'trigger'
  | 'external'
  | 'unregistered'
  | 'conflict'
  | 'unknown';

export type RuntimeServiceState =
  | 'running'
  | 'stopped'
  | 'starting'
  | 'stopping'
  | 'reloading'
  | 'failed'
  | 'degraded'
  | 'unknown';

export type ServiceScope = 'system' | 'user' | 'none' | 'unknown';

export type ServiceManagerKind =
  | 'systemd'
  | 'launchd'
  | 'windows-scm'
  | 'docker'
  | 'none'
  | 'unknown';

export type DeploymentProfile =
  | 'native-linux-root'
  | 'native-linux'
  | 'native-darwin'
  | 'native-windows'
  | 'docker-full'
  | 'docker-slim'
  | 'external'
  | 'unknown';

export interface CapabilityDeclaration {
  supported: boolean;
  read_only?: boolean;
  scope?: ServiceScope | string;
  reason: string;
}

export interface CapabilityMatrix {
  slot_update: CapabilityDeclaration;
  cpa_update: CapabilityDeclaration;
  service_status_read: CapabilityDeclaration;
  autostart_write: CapabilityDeclaration;
  service_register: CapabilityDeclaration;
  service_takeover: CapabilityDeclaration;
}

export interface ServiceOSDetails {
  identifier?: string;
  unit_file_state?: string;
  active_state?: string;
  sub_state?: string;
  load_state?: string;
  fragment_path?: string;
  drop_in_paths?: string[];
  aliases?: string[];
  also_units?: string[];
  masked?: boolean;
  static?: boolean;
  runtime_only?: boolean;
  indirect?: boolean;
  generated?: boolean;
  launchd_domain?: string;
  plist_path?: string;
  plist_present?: boolean;
  run_at_load?: boolean;
  keep_alive?: string;
  launchd_disabled?: boolean;
  launchd_loaded?: boolean;
  windows_start_type?: string;
  windows_delayed_auto?: boolean;
  windows_triggers?: boolean;
  windows_state?: string;
  conflict_identifiers?: string[];
  notes?: string[];
}

export interface BackgroundServiceStatus {
  schema_version: number;
  observed_at: string;
  authoritative_state: AuthoritativeServiceState | string;
  registration_state: RegistrationState | string;
  autostart_policy: AutostartPolicy | string;
  runtime_state: RuntimeServiceState | string;
  scope: ServiceScope | string;
  service_manager: ServiceManagerKind | string;
  deployment_profile: DeploymentProfile | string;
  deployment_variant: string;
  runtime_mode: string;
  host_platform: string;
  read_only: boolean;
  service_identifier?: string;
  os_details: ServiceOSDetails;
  capabilities: CapabilityMatrix;
  manual_guidance?: string[];
  probe_error_code?: string;
}

const REQUIRED_CAPABILITY_KEYS: Array<keyof CapabilityMatrix> = [
  'slot_update',
  'cpa_update',
  'service_status_read',
  'autostart_write',
  'service_register',
  'service_takeover',
];

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return Boolean(value && typeof value === 'object' && !Array.isArray(value));
}

function isOptionalString(value: unknown): boolean {
  return value === undefined || typeof value === 'string';
}

function isOptionalBoolean(value: unknown): boolean {
  return value === undefined || typeof value === 'boolean';
}

function isOptionalStringArray(value: unknown): boolean {
  return value === undefined || (Array.isArray(value) && value.every((item) => typeof item === 'string'));
}

function isValidCapabilityDeclaration(value: unknown): value is CapabilityDeclaration {
  if (!isPlainObject(value)) return false;
  return (
    typeof value.supported === 'boolean' &&
    typeof value.reason === 'string' &&
    isOptionalBoolean(value.read_only) &&
    isOptionalString(value.scope)
  );
}

function isValidServiceOSDetails(value: unknown): value is ServiceOSDetails {
  if (!isPlainObject(value)) return false;
  return (
    isOptionalString(value.identifier) &&
    isOptionalString(value.unit_file_state) &&
    isOptionalString(value.active_state) &&
    isOptionalString(value.sub_state) &&
    isOptionalString(value.load_state) &&
    isOptionalString(value.fragment_path) &&
    isOptionalStringArray(value.drop_in_paths) &&
    isOptionalStringArray(value.aliases) &&
    isOptionalStringArray(value.also_units) &&
    isOptionalBoolean(value.masked) &&
    isOptionalBoolean(value.static) &&
    isOptionalBoolean(value.runtime_only) &&
    isOptionalBoolean(value.indirect) &&
    isOptionalBoolean(value.generated) &&
    isOptionalString(value.launchd_domain) &&
    isOptionalString(value.plist_path) &&
    isOptionalBoolean(value.plist_present) &&
    isOptionalBoolean(value.run_at_load) &&
    isOptionalString(value.keep_alive) &&
    isOptionalBoolean(value.launchd_disabled) &&
    isOptionalBoolean(value.launchd_loaded) &&
    isOptionalString(value.windows_start_type) &&
    isOptionalBoolean(value.windows_delayed_auto) &&
    isOptionalBoolean(value.windows_triggers) &&
    isOptionalString(value.windows_state) &&
    isOptionalStringArray(value.conflict_identifiers) &&
    isOptionalStringArray(value.notes)
  );
}

export function isValidBackgroundServiceStatus(value: unknown): value is BackgroundServiceStatus {
  if (!isPlainObject(value)) return false;
  if (
    value.schema_version !== 1 ||
    typeof value.observed_at !== 'string' ||
    typeof value.authoritative_state !== 'string' ||
    typeof value.registration_state !== 'string' ||
    typeof value.autostart_policy !== 'string' ||
    typeof value.runtime_state !== 'string' ||
    typeof value.scope !== 'string' ||
    typeof value.service_manager !== 'string' ||
    typeof value.deployment_profile !== 'string' ||
    typeof value.deployment_variant !== 'string' ||
    typeof value.runtime_mode !== 'string' ||
    typeof value.host_platform !== 'string' ||
    typeof value.read_only !== 'boolean' ||
    !isOptionalString(value.service_identifier) ||
    !isOptionalStringArray(value.manual_guidance) ||
    !isOptionalString(value.probe_error_code) ||
    !isValidServiceOSDetails(value.os_details) ||
    !isPlainObject(value.capabilities)
  ) {
    return false;
  }
  const caps = value.capabilities;
  return REQUIRED_CAPABILITY_KEYS.every((key) => isValidCapabilityDeclaration(caps[key]));
}

export const backgroundServiceApi = {
  async getStatus(
    base: string,
    key: string,
    signal?: AbortSignal
  ): Promise<BackgroundServiceStatus> {
    if (__PANEL_LITE__) {
      throw new Error('Manager API is unavailable in Panel Lite');
    }
    const normalizedBase = normalizeUsageServiceBase(base).replace(/\/+$/, '');
    const url = `${normalizedBase}/usage-service/background-service`;
    const response = await axios.request<BackgroundServiceStatus>(
      withSameOriginEdgeAuthAxiosConfig(url, {
        url,
        method: 'GET',
        timeout: 15_000,
        signal,
        headers: {
          Authorization: `Bearer ${key}`,
        },
      })!
    );
    if (!isValidBackgroundServiceStatus(response.data)) {
      throw new Error('Invalid background service status response');
    }
    return response.data;
  },
};
