import type { ReactNode } from "react";
import { RefreshCw } from "lucide-react";

export interface PageHeaderProps {
  title: string;
  subtitle?: ReactNode;
  actions?: ReactNode;
  className?: string;
}

export function PageHeader({ title, subtitle, actions, className }: PageHeaderProps) {
  return (
    <header
      className={`workspace-header ${className ?? ""}`}
    >
      <div className="flex min-h-10 min-w-0 max-w-full flex-col justify-center [overflow-wrap:anywhere] max-md:min-h-11">
        <h1 className="text-2xl leading-8 font-semibold tracking-tight text-zinc-950">{title}</h1>
        {subtitle !== undefined && subtitle !== null && (
          <span className="ui-meta mt-1 block">{subtitle}</span>
        )}
      </div>
      {actions !== undefined && actions !== null && (
        <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">{actions}</div>
      )}
    </header>
  );
}

export interface EmptyStateProps {
  icon?: ReactNode;
  title: string;
  description?: ReactNode;
  action?: ReactNode;
  className?: string;
}

export function EmptyState({ icon, title, description, action, className }: EmptyStateProps) {
  return (
    <div
      className={`flex flex-1 flex-col items-center justify-center px-6 py-12 text-center ${className ?? ""}`}
    >
      {icon !== undefined && icon !== null && (
        <div className="mb-3 flex h-10 w-10 items-center justify-center rounded-full border border-zinc-200 bg-zinc-50 text-zinc-500">
          {icon}
        </div>
      )}
      <div className="text-base font-semibold text-zinc-900">{title}</div>
      {description !== undefined && description !== null && (
        <p className="mt-1 max-w-prose text-sm leading-relaxed text-zinc-600">{description}</p>
      )}
      {action !== undefined && action !== null && <div className="mt-4">{action}</div>}
    </div>
  );
}

export interface LoadingStateProps {
  label?: string;
  className?: string;
}

export function LoadingState({ label = "Loading...", className }: LoadingStateProps) {
  return (
    <div
      className={`flex flex-1 items-center justify-center gap-2 px-6 py-12 text-sm text-zinc-600 ${className ?? ""}`}
    >
      <RefreshCw className="h-3.5 w-3.5 animate-spin text-zinc-400" />
      <span>{label}</span>
    </div>
  );
}

export function SectionTitle({ children, count }: { children: ReactNode; count?: number }) {
  return (
    <h2 className="ui-section-title pb-3">
      {children}
      {count !== undefined && <span className="ui-meta tabular-nums">{count}</span>}
    </h2>
  );
}
