import type { ComponentProps, HTMLAttributes } from "react";
import { lazy, memo, Suspense } from "react";
import { Streamdown } from "streamdown/core";
import { streamdownCodePlugin } from "../../lib/code-highlight";
import type { UIMessage } from "../../lib/ui-types";
import { cn } from "../../lib/utils";
import { Button } from "../ui/button";

export type MessageProps = HTMLAttributes<HTMLDivElement> & {
  from: UIMessage["role"];
};

export const Message = ({ className, from, ...props }: MessageProps) => (
  <div
    className={cn(
      "group flex w-full max-w-[95%] flex-col gap-2",
      from === "user" ? "is-user ml-auto justify-end" : "is-assistant",
      className
    )}
    {...props}
  />
);

export type MessageContentProps = HTMLAttributes<HTMLDivElement>;

export const MessageContent = ({
  children,
  className,
  ...props
}: MessageContentProps) => (
  <div
    className={cn(
      "flex w-fit min-w-0 max-w-full flex-col gap-2 overflow-hidden text-sm leading-relaxed",
      "group-[.is-user]:ml-auto group-[.is-user]:rounded-lg group-[.is-user]:bg-secondary group-[.is-user]:px-4 group-[.is-user]:py-2.5 group-[.is-user]:text-foreground",
      "group-[.is-assistant]:text-foreground",
      className
    )}
    {...props}
  >
    {children}
  </div>
);

export type MessageActionsProps = ComponentProps<"div">;

export const MessageActions = ({
  className,
  children,
  ...props
}: MessageActionsProps) => (
  <div className={cn("flex items-center gap-1", className)} {...props}>
    {children}
  </div>
);

export type MessageActionProps = ComponentProps<typeof Button> & {
  tooltip?: string;
  label?: string;
};

export const MessageAction = ({
  tooltip,
  children,
  label,
  variant = "ghost",
  size = "icon-sm",
  ...props
}: MessageActionProps) => (
  <Button
    size={size}
    title={tooltip ?? label}
    type="button"
    variant={variant}
    {...props}
  >
    {children}
    <span className="sr-only">{label || tooltip}</span>
  </Button>
);

const HtmlStreamdown = lazy(() => import("streamdown").then(m => ({ default: m.Streamdown })));
const STREAMDOWN_PLUGINS = { code: streamdownCodePlugin };
const STREAMDOWN_THEMES: [string, string] = ["github-light-default", "github-dark-default"];
const STREAMDOWN_CONTROLS = { table: false, code: { copy: true, download: false } };

export type MessageResponseProps = ComponentProps<typeof Streamdown>;

export const MessageResponse = memo(
  ({ className, ...props }: MessageResponseProps) => {
    const Renderer = props.children?.includes("<") ? HtmlStreamdown : Streamdown;
    return (
      <Suspense fallback={<span className="whitespace-pre-wrap">{props.children}</span>}>
        <Renderer
          controls={STREAMDOWN_CONTROLS}
          plugins={STREAMDOWN_PLUGINS}
          shikiTheme={STREAMDOWN_THEMES}
          className={cn(
            "size-full [&>*:first-child]:mt-0 [&>*:last-child]:mb-0 [&_div:has(>table)]:!max-h-none [&_div:has(>table)]:!overflow-y-visible",
            className
          )}
          {...props}
        />
      </Suspense>
    );
  },
  (prevProps, nextProps) =>
    prevProps.children === nextProps.children &&
    nextProps.isAnimating === prevProps.isAnimating
);

MessageResponse.displayName = "MessageResponse";

export type MessageToolbarProps = ComponentProps<"div">;

export const MessageToolbar = ({
  className,
  children,
  ...props
}: MessageToolbarProps) => (
  <div
    className={cn(
      "mt-3 flex w-full items-center justify-between gap-4",
      className
    )}
    {...props}
  >
    {children}
  </div>
);
