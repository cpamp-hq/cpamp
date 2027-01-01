import { IconBot } from '@/components/ui/icons';
import { useThemeStore } from '@/stores';
import { resolveSessionClientIcon } from '../model/entityIcons';

export function SessionIdentityIcon({ clients, hasChildren, brandSize }: {
  clients: readonly string[];
  hasChildren: boolean;
  brandSize: number;
}) {
  const theme = useThemeStore(state => state.resolvedTheme);
  const src = resolveSessionClientIcon(clients, theme);
  if (src) return <img src={src} alt="" aria-hidden="true" width={brandSize} height={brandSize} />;

  const singleCategory = clients.length === 1 ? clients[0].trim().toLowerCase() : '';
  if (singleCategory === 'browser') {
    return (
      <svg width="16" height="16" viewBox="0 0 16 16" fill="none" aria-hidden="true">
        <circle cx="8" cy="8" r="6" stroke="currentColor" strokeWidth="1.4" />
        <ellipse cx="8" cy="8" rx="2.75" ry="6" stroke="currentColor" strokeWidth="1.3" />
        <path d="M2.4 8h11.2M3.5 5h9M3.5 11h9" stroke="currentColor" strokeWidth="1.2" strokeLinecap="round" />
      </svg>
    );
  }
  if (singleCategory === 'cli-http') {
    return (
      <svg width="16" height="16" viewBox="0 0 16 16" fill="none" aria-hidden="true">
        <rect x="2" y="2.75" width="12" height="10.5" rx="2" stroke="currentColor" strokeWidth="1.4" />
        <path d="M5 6.25L7.25 8 5 9.75M8.5 9.75H11" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" strokeLinejoin="round" />
      </svg>
    );
  }

  if (!hasChildren) return <IconBot size={16} aria-hidden="true" />;
  return (
    <svg width="16" height="16" viewBox="0 0 16 16" fill="none" aria-hidden="true">
      <circle cx="4" cy="3.5" r="2" stroke="currentColor" strokeWidth="1.4" />
      <circle cx="12" cy="5" r="1.75" stroke="currentColor" strokeWidth="1.4" />
      <circle cx="4" cy="12.5" r="2" stroke="currentColor" strokeWidth="1.4" />
      <path d="M4 5.5v5M4 7.5c0-1.5 2-2.5 6.25-2.5" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" />
    </svg>
  );
}
