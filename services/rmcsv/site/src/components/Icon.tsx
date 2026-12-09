import type { SVGProps } from 'react';
export function Icon({
  name,
  size = 16,
  ...props
}: SVGProps<SVGSVGElement> & { name: string; size?: number }) {
  return (
    <svg width={size} height={size} aria-hidden='true' {...props}>
      <use href={`./icons.svg#${name}`} />
    </svg>
  );
}
