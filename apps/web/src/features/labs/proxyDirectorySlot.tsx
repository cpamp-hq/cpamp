import type { ReactNode } from 'react';
import { Input } from '@/components/ui/Input';
import { LabSlot } from './LabSlot';
import type { ProxyUrlComboboxProps } from './proxyDirectory/types';

export const PROXY_DIRECTORY_FEATURE = 'proxy_directory';
export const PROXY_DIRECTORY_SLOT = 'form.proxy-url';

/** Preserves the host's controlled input and field presentation when inactive. */
interface ProxyFieldProps extends ProxyUrlComboboxProps {
  instanceKey?: string;
  active?: boolean;
}

export function ProxyUrlLabSlot({ fallback, instanceKey, active = true, ...slotProps }: ProxyFieldProps & {
  fallback: ReactNode;
}) {
  if (__PANEL_LITE__ || !active) return <>{fallback}</>;
  return (
    <LabSlot
      featureId={PROXY_DIRECTORY_FEATURE}
      slotId={PROXY_DIRECTORY_SLOT}
      instanceKey={instanceKey}
      slotProps={slotProps}
      fallback={fallback}
    />
  );
}

export function ProxyUrlLabInput(props: ProxyFieldProps) {
  const { label, value, onChange, placeholder, disabled, helperText, error } = props;
  return (
    <ProxyUrlLabSlot
      {...props}
      fallback={
        <Input
          label={label}
          value={value}
          onChange={(event) => onChange(event.target.value)}
          placeholder={placeholder}
          disabled={disabled}
          hint={helperText}
          error={error}
        />
      }
    />
  );
}
