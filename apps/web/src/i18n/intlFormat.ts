/**
 * Safe `Intl.*` formatting helpers backed by BCP-47 locale validation and
 * explicit `'en'` fallback negotiation.
 *
 * Unknown, unsupported, or malformed locale tags never throw `RangeError` and
 * never silently inherit a non-English host default locale. Carries no store,
 * storage, or i18next dependencies.
 */

import { resolveSafeIntlLocale } from './locale';

const DEFAULT_DATE_TIME_OPTIONS: Intl.DateTimeFormatOptions = {
  year: 'numeric',
  month: '2-digit',
  day: '2-digit',
  hour: '2-digit',
  minute: '2-digit',
  second: '2-digit',
};

const DEFAULT_DATE_OPTIONS: Intl.DateTimeFormatOptions = {
  year: 'numeric',
  month: '2-digit',
  day: '2-digit',
};

const DEFAULT_TIME_OPTIONS: Intl.DateTimeFormatOptions = {
  hour: '2-digit',
  minute: '2-digit',
  second: '2-digit',
};

function toValidDate(value: Date | number): Date | null {
  const date = value instanceof Date ? value : new Date(value);
  return Number.isNaN(date.getTime()) ? null : date;
}

export function buildIntlLocaleCandidates(locale?: string | null): string | string[] {
  const safeLocale = resolveSafeIntlLocale(locale, 'en');
  return safeLocale === 'en' ? 'en' : [safeLocale, 'en'];
}

export function formatLocaleNumber(
  value: number,
  locale?: string | null,
  options?: Intl.NumberFormatOptions
): string {
  if (!Number.isFinite(value)) return String(value);
  const locales = buildIntlLocaleCandidates(locale);
  try {
    return new Intl.NumberFormat(locales, options).format(value);
  } catch {
    try {
      return new Intl.NumberFormat('en', options).format(value);
    } catch {
      return String(value);
    }
  }
}

export function formatLocaleDateTime(
  value: Date | number,
  locale?: string | null,
  options: Intl.DateTimeFormatOptions = DEFAULT_DATE_TIME_OPTIONS
): string {
  const date = toValidDate(value);
  if (!date) return '';
  const locales = buildIntlLocaleCandidates(locale);
  try {
    return new Intl.DateTimeFormat(locales, options).format(date);
  } catch {
    try {
      return new Intl.DateTimeFormat('en', options).format(date);
    } catch {
      return date.toISOString();
    }
  }
}

export function formatLocaleDate(
  value: Date | number,
  locale?: string | null,
  options: Intl.DateTimeFormatOptions = DEFAULT_DATE_OPTIONS
): string {
  return formatLocaleDateTime(value, locale, options);
}

export function formatLocaleTime(
  value: Date | number,
  locale?: string | null,
  options: Intl.DateTimeFormatOptions = DEFAULT_TIME_OPTIONS
): string {
  return formatLocaleDateTime(value, locale, options);
}

export function formatLocaleRelativeTime(
  value: number,
  unit: Intl.RelativeTimeFormatUnit,
  locale?: string | null,
  options: Intl.RelativeTimeFormatOptions = { numeric: 'always', style: 'long' }
): string {
  const locales = buildIntlLocaleCandidates(locale);
  try {
    return new Intl.RelativeTimeFormat(locales, options).format(value, unit);
  } catch {
    try {
      return new Intl.RelativeTimeFormat('en', options).format(value, unit);
    } catch {
      return `${value} ${unit}`;
    }
  }
}
