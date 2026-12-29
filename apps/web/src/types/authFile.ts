/**
 * 认证文件相关类型
 * 基于原项目 src/modules/auth-files.js
 */

import type { RecentRequestBucket } from '@/utils/recentRequests';

export type AuthFileType =
  | 'qwen'
  | 'kimi'
  | 'gemini'
  | 'aistudio'
  | 'claude'
  | 'codex'
  | 'antigravity'
  | 'xai'
  | 'iflow'
  | 'vertex'
  | 'devin'
  | 'meta'
  | 'empty'
  | 'unknown';

export interface AuthFileItem {
  id?: string;
  name: string;
  type?: AuthFileType | string;
  provider?: string;
  size?: number;
  authIndex?: string | number | null;
  runtimeOnly?: boolean | string;
  disabled?: boolean;
  weight?: number;
  unavailable?: boolean;
  status?: string;
  statusMessage?: string;
  lastRefresh?: string | number;
  modified?: number;
  success?: unknown;
  failed?: unknown;
  project_id?: string;
  projectId?: string;
  gemini_virtual_project?: string;
  geminiVirtualProject?: string;
  recent_requests?: RecentRequestBucket[];
  recentRequests?: RecentRequestBucket[];
  adopted?: boolean | string;
  adopted_at?: string | number;
  adoptedAt?: string | number;
  renewal_verified?: boolean | string;
  renewalVerified?: boolean | string;
  last_renewal_verified_at?: string | number;
  lastRenewalVerifiedAt?: string | number;
  inference_verified?: boolean | string;
  inferenceVerified?: boolean | string;
  last_inference_verified_at?: string | number;
  lastInferenceVerifiedAt?: string | number;
  requires_sign_in?: boolean | string;
  requiresSignIn?: boolean | string;
  recovery_stage?: string;
  recoveryStage?: string;
  refresh_error?: unknown;
  refreshError?: unknown;
  [key: string]: unknown;
}

export interface AuthFilesResponse {
  files: AuthFileItem[];
  total?: number;
}
