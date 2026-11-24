import { useState } from 'react';
import { cn } from '@/lib/utils';

interface PortalBrandMarkProps {
  customLogoUrl?: string | null;
  className?: string;
}

const DEFAULT_LEGACY_LOGO_RE = /(?:^|\/)logo\.(?:jpg|jpeg|png|svg|webp)$/i;

/**
 * Bespoke optical vector emblem for the Lab Kiki Portal.
 * Renders an uploaded custom brand logo only when explicitly configured to a
 * non-legacy asset; never falls back to the legacy cyan AxonHub `/logo.jpg`.
 */
export function PortalBrandMark({ customLogoUrl, className }: PortalBrandMarkProps) {
  const [imgFailed, setImgFailed] = useState(false);
  const trimmed = customLogoUrl?.trim() || '';
  const useCustomImg = Boolean(trimmed && !imgFailed && !DEFAULT_LEGACY_LOGO_RE.test(trimmed));

  if (useCustomImg) {
    return (
      <img
        src={trimmed}
        alt=''
        className={cn('size-7 shrink-0 rounded-md object-cover', className)}
        onError={() => setImgFailed(true)}
      />
    );
  }

  return (
    <svg
      viewBox='0 0 32 32'
      fill='none'
      aria-hidden='true'
      data-testid='portal-brand-mark'
      className={cn('size-7 shrink-0', className)}
    >
      {/* Warm obsidian editorial seal in light mode, warm parchment seal in dark mode */}
      <rect width='32' height='32' rx='7.5' className='fill-[#221e1b] dark:fill-[#f4efe6]' />
      <rect
        x='0.75'
        y='0.75'
        width='30.5'
        height='30.5'
        rx='6.75'
        strokeWidth='1.25'
        className='stroke-[#faf8f5]/15 dark:stroke-[#221e1b]/15'
      />
      {/* Editorial spine + geometric Kiki prism stroke */}
      <path
        d='M9.5 8.25V23.75'
        strokeWidth='2.6'
        strokeLinecap='round'
        className='stroke-[#faf8f5] dark:stroke-[#221e1b]'
      />
      <path
        d='M21.25 9.25L13.25 16L21.75 23.25'
        strokeWidth='2.5'
        strokeLinecap='round'
        strokeLinejoin='round'
        className='stroke-[#faf8f5] dark:stroke-[#221e1b]'
      />
      {/* Terracotta routing focal node */}
      <circle cx='22.5' cy='9.25' r='2.25' className='fill-[#d4723b] dark:fill-[#9e4d22]' />
    </svg>
  );
}
