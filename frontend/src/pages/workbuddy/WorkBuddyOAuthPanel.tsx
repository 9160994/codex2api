import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { CheckCircle2, ExternalLink, Loader2, RefreshCw } from "lucide-react";
import { api } from "../../api";
import type { ProxyRow } from "../../api";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import { ProxyField } from "../../components/ProxyField";
import { useToast } from "../../hooks/useToast";
import { getErrorMessage } from "../../utils/error";
import { FieldHint, FieldLabel } from "./WorkBuddyFormFields";

type Phase = "idle" | "waiting" | "done" | "expired" | "error";

/** 轮询间隔：授权完成通常要几十秒，2.5s 足够及时又不会把上游刷爆。 */
const POLL_INTERVAL_MS = 2500;

/**
 * WorkBuddy 设备授权添加账号。
 *
 * 上游流程是「服务端签发 state → 用户在浏览器登录 → 客户端轮询换 token」：
 *   1. 点「获取授权链接」→ 后端 /oauth/start 拿 auth_url，同时在服务端存 state
 *   2. 用户在新标签打开 auth_url 完成登录
 *   3. 本组件每 2.5s 调 /oauth/poll；未完成返回 pending，完成后服务端直接建号
 *
 * 关键设计：轮询由前端驱动而不是后端长轮询。后端长连接会在用户关掉弹窗后
 * 白白挂着，前端轮询则随组件卸载立刻停止（见 cleanup）。
 */
export default function WorkBuddyOAuthPanel({
  proxies,
  onAdded,
}: {
  proxies: ProxyRow[];
  onAdded: () => Promise<void> | void;
}) {
  const { t } = useTranslation();
  const { showToast } = useToast();

  const [realm, setRealm] = useState("cn");
  const [name, setName] = useState("");
  const [proxyUrl, setProxyUrl] = useState("");
  const [authUrl, setAuthUrl] = useState("");
  const [sessionId, setSessionId] = useState("");
  const [phase, setPhase] = useState<Phase>("idle");
  const [errorText, setErrorText] = useState("");
  const [starting, setStarting] = useState(false);
  const [remaining, setRemaining] = useState(0);

  // 轮询定时器与「是否仍然挂载」标记：组件卸载后必须停掉，否则会一直打接口。
  const timerRef = useRef<ReturnType<typeof setInterval> | null>(null);
  const aliveRef = useRef(true);

  const stopPolling = useCallback(() => {
    if (timerRef.current) {
      clearInterval(timerRef.current);
      timerRef.current = null;
    }
  }, []);

  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
      stopPolling();
    };
  }, [stopPolling]);

  // 倒计时：会话过期后停止轮询并提示重新获取。
  useEffect(() => {
    if (phase !== "waiting" || remaining <= 0) return;
    const tick = setInterval(() => {
      setRemaining((current) => {
        const next = current - 1;
        if (next <= 0) {
          stopPolling();
          setPhase("expired");
        }
        return Math.max(0, next);
      });
    }, 1000);
    return () => clearInterval(tick);
  }, [phase, remaining, stopPolling]);

  const handleStart = async () => {
    if (starting) return;
    setStarting(true);
    setErrorText("");
    setAuthUrl("");
    setSessionId("");
    try {
      const response = await api.startWorkBuddyOAuth({
        realm,
        proxy_url: proxyUrl.trim() || undefined,
      });
      setAuthUrl(response.auth_url);
      setSessionId(response.session_id);
      setRemaining(response.expires_in);
      setPhase("waiting");
      startPolling(response.session_id);
    } catch (startError) {
      setErrorText(getErrorMessage(startError));
      setPhase("error");
    } finally {
      setStarting(false);
    }
  };

  const startPolling = useCallback(
    (session: string) => {
      stopPolling();
      timerRef.current = setInterval(() => {
        void (async () => {
          if (!aliveRef.current) return;
          try {
            const result = await api.pollWorkBuddyOAuth({
              session_id: session,
              name: name.trim() || undefined,
              proxy_url: proxyUrl.trim() || undefined,
            });
            if (!aliveRef.current) return;
            if (result.status === "ok") {
              stopPolling();
              setPhase("done");
              showToast(
                t("workbuddy.oauthAdded", { nickname: result.nickname || result.uid || "" }),
                "success",
              );
              await onAdded();
            }
          } catch (pollError) {
            if (!aliveRef.current) return;
            // 会话过期/不存在属于终止条件，其他错误（网络抖动）继续等下一轮。
            const message = getErrorMessage(pollError);
            if (message.includes("过期") || message.includes("不存在")) {
              stopPolling();
              setErrorText(message);
              setPhase("expired");
            }
          }
        })();
      }, POLL_INTERVAL_MS);
    },
    [name, onAdded, proxyUrl, showToast, stopPolling, t],
  );

  const realmOptions = [
    { label: t("workbuddy.realmCN"), value: "cn" },
    { label: t("workbuddy.realmGlobal"), value: "global" },
  ];

  return (
    <div className="space-y-3.5">
      <div className="grid gap-3 sm:grid-cols-2">
        <label className="block space-y-1.5">
          <FieldLabel>{t("workbuddy.realm")}</FieldLabel>
          <Select
            aria-label={t("workbuddy.realm")}
            value={realm}
            onValueChange={setRealm}
            options={realmOptions}
            compact
            disabled={phase === "waiting"}
          />
          <FieldHint>{t("workbuddy.oauthRealmHint")}</FieldHint>
        </label>
        <label className="block space-y-1.5">
          <FieldLabel>{t("workbuddy.name")}</FieldLabel>
          <Input
            value={name}
            onChange={(event) => setName(event.target.value)}
            placeholder={t("workbuddy.namePlaceholder")}
            disabled={phase === "waiting"}
          />
        </label>
      </div>

      <ProxyField
        value={proxyUrl}
        onChange={setProxyUrl}
        proxies={proxies}
      />

      {phase === "idle" || phase === "error" ? (
        <Button onClick={() => void handleStart()} disabled={starting} className="w-full">
          {starting ? <Loader2 className="animate-spin" /> : <ExternalLink />}
          {starting ? t("workbuddy.oauthStarting") : t("workbuddy.oauthStart")}
        </Button>
      ) : null}

      {errorText ? (
        <p className="rounded-lg border border-destructive/30 bg-destructive/5 px-3 py-2 text-[12px] text-destructive">
          {errorText}
        </p>
      ) : null}

      {authUrl ? (
        <div className="space-y-2 rounded-xl border border-border/70 bg-muted/25 p-3">
          <div className="text-[11px] font-semibold text-foreground">{t("workbuddy.oauthLinkTitle")}</div>
          <div className="flex items-center gap-2">
            <Input value={authUrl} readOnly className="font-mono text-[11px]" onFocus={(e) => e.currentTarget.select()} />
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => window.open(authUrl, "_blank", "noopener,noreferrer")}
            >
              <ExternalLink className="size-3.5" />
              {t("workbuddy.oauthOpen")}
            </Button>
          </div>
          <p className="text-[11px] leading-relaxed text-muted-foreground">
            {t("workbuddy.oauthLinkHint")}
          </p>
        </div>
      ) : null}

      {phase === "waiting" ? (
        <div className="flex items-center justify-between rounded-lg border border-primary/25 bg-primary/5 px-3 py-2 text-[12px] text-primary">
          <span className="inline-flex items-center gap-1.5">
            <Loader2 className="size-3.5 animate-spin" />
            {t("workbuddy.oauthWaiting")}
          </span>
          <span className="tabular-nums text-muted-foreground">
            {t("workbuddy.oauthRemaining", { seconds: remaining })}
          </span>
        </div>
      ) : null}

      {phase === "done" ? (
        <div className="flex items-center gap-1.5 rounded-lg border border-emerald-500/30 bg-emerald-500/10 px-3 py-2 text-[12px] text-emerald-700 dark:text-emerald-300">
          <CheckCircle2 className="size-3.5" />
          {t("workbuddy.oauthDone")}
        </div>
      ) : null}

      {phase === "expired" ? (
        <div className="space-y-2">
          <p className="text-[12px] text-amber-600 dark:text-amber-400">{t("workbuddy.oauthExpired")}</p>
          <Button variant="outline" className="w-full" onClick={() => void handleStart()}>
            <RefreshCw className="size-3.5" />
            {t("workbuddy.oauthRetry")}
          </Button>
        </div>
      ) : null}
    </div>
  );
}
