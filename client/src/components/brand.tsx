import { cn } from '@client/lib/utils';

/** The addon's mark: the violet diamond with a play triangle from its logo. */
export function BrandMark({ className }: { className?: string }) {
  return (
    <svg
      viewBox="0 0 32 32"
      aria-hidden="true"
      className={cn('size-7 shrink-0', className)}
    >
      <defs>
        <linearGradient id="brand-gradient" x1="0" y1="0" x2="1" y2="1">
          <stop offset="0%" stopColor="var(--brand-from)" />
          <stop offset="100%" stopColor="var(--brand-to)" />
        </linearGradient>
      </defs>
      <rect
        x="5"
        y="5"
        width="22"
        height="22"
        rx="5"
        transform="rotate(45 16 16)"
        fill="url(#brand-gradient)"
      />
      <path d="M13.5 11.5v9l7-4.5z" fill="white" />
    </svg>
  );
}

export function Brand({
  className,
  hideNameOnMobile = false,
}: {
  className?: string;
  hideNameOnMobile?: boolean;
}) {
  return (
    <span className={cn('inline-flex items-center gap-2', className)}>
      <BrandMark />
      <span
        className={cn(
          'text-[15px] font-semibold tracking-tight',
          hideNameOnMobile && 'max-sm:sr-only',
        )}
      >
        SNA
      </span>
    </span>
  );
}
