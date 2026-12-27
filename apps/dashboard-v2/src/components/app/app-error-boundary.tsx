import { Component, type ErrorInfo, type ReactNode } from "react";
import { t } from "@amadeus/chat-core/i18n";

interface AppErrorBoundaryProps {
  children: ReactNode;
}

interface AppErrorBoundaryState {
  error: Error | null;
  componentStack: string;
}

export class AppErrorBoundary extends Component<
  AppErrorBoundaryProps,
  AppErrorBoundaryState
> {
  state: AppErrorBoundaryState = {
    error: null,
    componentStack: "",
  };

  static getDerivedStateFromError(error: Error): Partial<AppErrorBoundaryState> {
    return { error };
  }

  componentDidCatch(error: Error, info: ErrorInfo) {
    console.error("[AppErrorBoundary] Uncaught render error:", error, info.componentStack);
    this.setState({ componentStack: info.componentStack ?? "" });
  }

  private getErrorDetails() {
    const { error, componentStack } = this.state;
    if (!error) return "";

    return [
      t("Bir hata oluştu"),
      t("Hata mesajı:\n{message}", { message: error.message }),
      t("Bileşen yığını:\n{componentStack}", { componentStack: componentStack || t("(boş)") }),
      t("Hata yığını:\n{stack}", { stack: error.stack || t("(boş)") }),
    ].join("\n\n");
  }

  render() {
    const { error } = this.state;
    if (!error) return this.props.children;

    return (
      <div className="flex h-screen min-h-0 flex-col bg-background text-foreground">
        <div
          aria-hidden="true"
          className="h-[46px] shrink-0"
          data-tauri-drag-region=""
        />
        <main
          className="flex min-h-0 flex-1 flex-col gap-4 overflow-hidden pr-6 pb-6 pt-4"
          style={{ paddingLeft: "max(16px, var(--traffic-lights-inset, 0px))" }}
        >
          <header className="shrink-0">
            <h1 className="text-[20px] font-semibold">{t("Ekran çizilemedi")}</h1>
            <p className="mt-2 max-w-[560px] text-[14px] leading-5 text-muted-foreground">{t("Uygulama beklenmedik bir sorunla karşılaştı. Yeniden yüklemek çoğu zaman düzeltir; kayıtlı sohbetlerin durur.")}</p>
          </header>
          <div className="flex shrink-0 flex-wrap gap-2">
            <button
              className="inline-flex h-9 items-center justify-center rounded-md bg-primary px-4 text-sm font-medium text-primary-foreground transition-opacity hover:opacity-90 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              onClick={() => window.location.reload()}
              type="button"
            >
              {t("Yeniden yükle")}
            </button>
            <button
              className="inline-flex h-9 items-center justify-center rounded-md border border-border bg-secondary px-4 text-sm font-medium text-secondary-foreground transition-colors hover:bg-muted focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              onClick={() => {
                void navigator.clipboard.writeText(this.getErrorDetails()).catch((copyError: unknown) => {
                  console.error("[AppErrorBoundary] Failed to copy error details:", copyError);
                });
              }}
              type="button"
            >
              {t("Hatayı kopyala")}
            </button>
          </div>
          <details className="min-h-0 overflow-auto text-[13px] text-muted-foreground">
            <summary className="cursor-pointer">{t("Teknik ayrıntı")}</summary>
            <pre className="mt-2 rounded-md border border-border bg-surface p-4 font-mono text-xs leading-5 select-text whitespace-pre-wrap break-words">
              {this.getErrorDetails()}
            </pre>
          </details>
        </main>
      </div>
    );
  }
}
