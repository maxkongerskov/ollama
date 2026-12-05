import { useState } from "react";
import { Field, Label, Description } from "@/components/ui/fieldset";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Text } from "@/components/ui/text";
import { CpuChipIcon, ArrowPathIcon } from "@heroicons/react/20/solid";
import { useQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { getLlamaCppStatus, installLlamaCppBackend } from "@/api";

/**
 * llama.cpp backend card for the Settings page.
 *
 * Shows the running llama.cpp build (bundled or an installed update), the
 * latest known unslothai/llama.cpp release, and an in-place "Update backend"
 * action that downloads and activates a newer prebuilt release.
 *
 * The card hides itself when the status endpoint is unavailable (e.g. an
 * older server that predates the fork feature).
 */
export function LlamaCppSettings() {
  const queryClient = useQueryClient();
  const [installError, setInstallError] = useState<string | null>(null);

  const { data: status, isError, isLoading } = useQuery({
    queryKey: ["llamacpp-status"],
    queryFn: getLlamaCppStatus,
    refetchInterval: (query) =>
      query.state.data?.updating ? 1000 : 60_000,
    retry: 1,
  });

  const installMutation = useMutation({
    mutationFn: installLlamaCppBackend,
    onSuccess: () => {
      setInstallError(null);
      // Start polling right away so progress shows up.
      void queryClient.invalidateQueries({ queryKey: ["llamacpp-status"] });
    },
    onError: (error: Error) => {
      setInstallError(error.message);
    },
  });

  // Hide the card entirely if the endpoint does not exist.
  if (isError && !status) {
    return null;
  }

  const running = status?.active || status?.bundled || "";
  const runningIsOverride = Boolean(status?.active);
  const upToDate =
    Boolean(status?.active) &&
    (!status?.latest || status.active === status.latest);
  const canUpdate =
    Boolean(status?.update) &&
    !status?.updating &&
    status?.active !== status?.latest;

  return (
    <div className="overflow-hidden rounded-xl bg-white dark:bg-neutral-800">
      <div className="p-4">
        <Field>
          <div className="flex items-start justify-between gap-4">
            <div className="flex items-start space-x-3 flex-1">
              <CpuChipIcon className="mt-1 h-5 w-5 flex-shrink-0 text-black dark:text-neutral-100" />
              <div className="min-w-0">
                <div className="flex items-center space-x-2">
                  <Label>llama.cpp backend</Label>
                  {status?.updating && (
                    <ArrowPathIcon className="h-3.5 w-3.5 animate-spin text-neutral-500" />
                  )}
                </div>
                <Description>
                  {isLoading ? (
                    "Checking backend version…"
                  ) : (
                    <>
                      Running{" "}
                      <span className="font-mono text-xs">{running || "unknown"}</span>
                      {runningIsOverride && (
                        <Badge className="ml-2">updated</Badge>
                      )}
                      {status?.latest ? (
                        <>
                          {" · latest release "}
                          <span className="font-mono text-xs">{status.latest}</span>
                        </>
                      ) : null}
                      {upToDate ? " · up to date" : null}
                    </>
                  )}
                </Description>
                {status?.updating && (
                  <Text className="mt-1 text-sm text-neutral-500 dark:text-neutral-400">
                    Updating backend… this downloads a verified release and
                    activates it for newly loaded models.
                  </Text>
                )}
              </div>
            </div>
            {canUpdate && (
              <Button
                type="button"
                color="dark"
                disabled={installMutation.isPending}
                onClick={() => installMutation.mutate()}
              >
                {installMutation.isPending ? "Starting…" : "Update backend"}
              </Button>
            )}
          </div>
          {(installError || status?.error) && (
            <div className="mt-3 p-3 bg-red-50 dark:bg-red-900/20 border border-red-200 dark:border-red-800 rounded-lg">
              <Text className="text-sm text-red-600 dark:text-red-400">
                {installError || status?.error}
              </Text>
            </div>
          )}
        </Field>
      </div>
    </div>
  );
}