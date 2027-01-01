import { useThemeStore } from '@/stores';
import {
  resolveAnalyticsEntityIcon,
  type AnalyticsEntityIconKind,
} from '../model/entityIcons';

export interface AnalyticsEntityIconProps {
  candidates: ReadonlyArray<string | undefined | null>;
  kind?: AnalyticsEntityIconKind;
  className?: string;
  size?: number;
}

export function AnalyticsEntityIcon({
  candidates,
  kind = 'auto',
  className,
  size = 15,
}: AnalyticsEntityIconProps) {
  const resolvedTheme = useThemeStore((state) => state.resolvedTheme);
  const src = resolveAnalyticsEntityIcon(candidates, resolvedTheme, kind);
  if (!src) return null;
  return (
    <img
      src={src}
      alt=""
      aria-hidden="true"
      width={size}
      height={size}
      className={className}
      style={
        className
          ? undefined
          : {
              width: `${size}px`,
              height: `${size}px`,
              flexShrink: 0,
              objectFit: 'contain',
            }
      }
    />
  );
}
