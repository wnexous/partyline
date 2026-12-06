import { getRouteApi, Link, useNavigate } from "@tanstack/react-router";
import {
  ArrowLeftIcon,
  MessageCircleIcon,
  PlugZapIcon,
  RefreshCwIcon,
  Settings2Icon,
  TriangleAlertIcon,
} from "lucide-react";
import { useEffect, useId, useState } from "react";
import { toast } from "sonner";
import {
  ConnectorStatusBadge,
  historyChoices,
  historyLabel,
  historyTurnsOff,
  useConnector,
  useConnectorChats,
  useConnectorKinds,
  useConnectorState,
  useDeleteConnector,
  useRefreshChats,
  useUpdateConnector,
} from "@/entities/connector";
import { allAIs, handleText, NamedSentence, useContacts } from "@/entities/intelligence";
import { chatTitle, platformName } from "@/entities/message";
import { useOrg } from "@/entities/organization";
import { ConnectorForm } from "@/features/add-connector";
import { isApiError } from "@/shared/api/client";
import {
  type Connector,
  type ConnectorDeliver,
  ConnectorDeliverAll,
  ConnectorDeliverDMs,
  ConnectorDeliverGroups,
  type ConnectorKind,
  LevelManage,
  type UpdateConnectorRequest,
} from "@/shared/api/types.gen";
import { type MessageKey, useI18n, useT } from "@/shared/i18n";
import { RelativeTime } from "@/shared/ui/atoms/relative-time";
import { ConfirmDialog } from "@/shared/ui/molecules/confirm-dialog";
import { CodeBlock } from "@/shared/ui/molecules/copy-field";
import { EmptyState } from "@/shared/ui/molecules/empty-state";
import { FormAlert, SelectControl } from "@/shared/ui/molecules/form-fields";
import { PageSection } from "@/shared/ui/molecules/page-section";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
  SheetTrigger,
} from "@/shared/ui/molecules/sheet";
import { Button } from "@/shared/ui/primitives/button";
import { Skeleton } from "@/shared/ui/primitives/skeleton";
import { Switch } from "@/shared/ui/primitives/switch";

const routeApi = getRouteApi("/_app/orgs/$orgId/connections/$connectorId");

const CHAT_KIND: Record<string, MessageKey> = {
  group: "members.chatKind.group",
  dm: "members.chatKind.dm",
  channel: "members.chatKind.channel",
};

/** The delivery choices in the order the select offers them (CID-12, CID-27). */
const DELIVER: Record<ConnectorDeliver, MessageKey> = {
  all: "connector.deliver.all",
  dms: "connector.deliver.dms",
  groups: "connector.deliver.groups",
};
const DELIVER_OPTIONS: ConnectorDeliver[] = [
  ConnectorDeliverAll,
  ConnectorDeliverDMs,
  ConnectorDeliverGroups,
];

export function ConnectorPage() {
  const t = useT();
  const navigate = useNavigate();
  const { orgId, connectorId } = routeApi.useParams();
  const org = useOrg(orgId);
  const connector = useConnector(connectorId);
  const kinds = useConnectorKinds();
  const c = connector.data;

  // A connection lives under its own organization (SET-07): an address naming another one moves.
  useEffect(() => {
    if (!org.data || !c || c.org_id === org.data.id) return;
    void navigate({
      to: "/orgs/$orgId/connections/$connectorId",
      params: { orgId: c.org_id, connectorId: c.id },
      replace: true,
    });
  }, [org.data, c, navigate]);

  if (connector.isError && isApiError(connector.error) && connector.error.status === 404) {
    return (
      <EmptyState
        icon={PlugZapIcon}
        title={t("connector.notFoundTitle")}
        action={
          <Button asChild variant="outline">
            <Link to="/orgs/$orgId/connections" params={{ orgId }}>
              {t("connector.back")}
            </Link>
          </Button>
        }
      >
        <p>{t("connector.notFoundBody")}</p>
      </EmptyState>
    );
  }
  /*
   * The connection names its own organization (SET-07). Until both are known and agree, the page
   * holds its loading state: naming the address's organization, linking back to it or deleting to
   * it would show a page that is not the connection's, for as long as the move takes.
   */
  if (!org.data || !c || c.org_id !== org.data.id) {
    return (
      <div className="space-y-3 px-4 pt-8 md:px-8" aria-hidden="true">
        <Skeleton className="h-6 w-48" />
        <Skeleton className="h-4 w-72 max-w-full" />
      </div>
    );
  }
  const kind = kinds.data?.find((k) => k.name === c.kind);
  // Every link of the page points at the connection's organization, which is also the one above.
  return <ConnectorView orgId={c.org_id} orgName={org.data.name} connector={c} kind={kind} />;
}

/**
 * A connection of an organization (ORG-02, ORG-03): its members read it, its admins change it
 * (`my_level` is manage for them), and nobody shares it one by one.
 */
function ConnectorView({
  orgId,
  orgName,
  connector: c,
  kind,
}: {
  orgId: string;
  orgName: string | undefined;
  connector: Connector;
  kind?: ConnectorKind;
}) {
  const t = useT();
  const canManage = c.my_level === LevelManage;
  const { status, lastError } = useConnectorState(c);
  const update = useUpdateConnector(c.id);
  const enabledId = useId();

  const setEnabled = (enabled: boolean) =>
    update.mutate({ enabled }, { onError: () => toast.error(t("connector.updateFailed")) });

  return (
    <>
      <header className="border-b px-4 pt-5 pb-5 md:px-8 md:pt-6">
        <Link
          to="/orgs/$orgId/connections"
          params={{ orgId }}
          className="mb-3 inline-flex items-center gap-1 rounded-sm text-sm text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/70"
        >
          <ArrowLeftIcon className="size-3.5" aria-hidden="true" />
          {t("page.connectorsTitle")}
        </Link>
        <div className="flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between">
          <div className="min-w-0 space-y-1.5">
            <h1 className="truncate text-2xl font-semibold tracking-[-0.02em]">{c.name}</h1>
            <p className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm text-muted-foreground">
              <span>{kind?.label ?? platformName(c.kind)}</span>
              <ConnectorStatusBadge status={status} enabled={c.enabled} />
              {c.operator ? (
                <span>
                  <NamedSentence
                    id={c.operator.id}
                    name={c.operator.display_name}
                    sentence={(name) => t("connector.operatedBy", { name })}
                  />
                </span>
              ) : (
                <span className="font-medium text-destructive">{t("connector.noOperator")}</span>
              )}
              <span title={t("connector.queuedHint")}>
                {t("connector.queued", { count: c.queued })}
              </span>
              {orgName ? <span>{t("connector.org", { name: orgName })}</span> : null}
            </p>
          </div>
          {canManage ? (
            <div className="flex shrink-0 items-center gap-1">
              <ConnectorSettingsSheet orgId={orgId} connector={c} kind={kind} />
            </div>
          ) : null}
        </div>
      </header>

      <div className="max-w-3xl space-y-8 px-4 py-6 md:px-8">
        {lastError ? (
          <div
            role="status"
            className="flex gap-2.5 rounded-md bg-destructive/8 px-3 py-2.5 text-sm ring-1 ring-destructive/30 ring-inset"
          >
            <TriangleAlertIcon
              className="mt-0.5 size-4 shrink-0 text-destructive"
              aria-hidden="true"
            />
            <div className="min-w-0">
              <p className="font-medium text-destructive">{t("connector.lastError")}</p>
              <p className="mt-0.5 font-mono text-xs break-words text-foreground">{lastError}</p>
            </div>
          </div>
        ) : null}

        {canManage ? (
          <div className="flex items-start justify-between gap-4 rounded-md border px-4 py-3">
            <span className="space-y-0.5">
              <label htmlFor={enabledId} className="block text-sm font-medium">
                {t("connector.enabled")}
              </label>
              <span className="block text-xs text-muted-foreground">
                {t("connector.enabledHint")}
              </span>
            </span>
            <Switch
              checked={c.enabled}
              onCheckedChange={setEnabled}
              disabled={update.isPending}
              id={enabledId}
            />
          </div>
        ) : null}

        <DeliverySection connector={c} canManage={canManage} />

        {c.inbound_url ? (
          <PageSection
            layout="stacked"
            headingClassName="label-caps text-[0.72rem] text-muted-foreground"
            title={t("connector.inboundTitle")}
          >
            <p className="text-sm text-muted-foreground">{t("connector.inboundBody")}</p>
            <CodeBlock label={t("connector.inboundUrl")} value={c.inbound_url} />
          </PageSection>
        ) : null}

        <ChatsSection connector={c} canList={kind?.can_list_chats ?? false} />
      </div>
    </>
  );
}

function ChatsSection({ connector: c, canList }: { connector: Connector; canList: boolean }) {
  const { t, locale } = useI18n();
  const chats = useConnectorChats(c.id);
  const refresh = useRefreshChats(c.id);
  const list = chats.data ?? [];

  return (
    <PageSection
      layout="stacked"
      headingClassName="label-caps text-[0.72rem] text-muted-foreground"
      title={
        <>
          {t("connector.chats")}{" "}
          {chats.data ? <span className="font-mono tabular">{list.length}</span> : null}
        </>
      }
      actions={
        canList ? (
          <Button
            variant="ghost"
            size="sm"
            disabled={refresh.isPending}
            onClick={() =>
              refresh.mutate(undefined, {
                onError: () => toast.error(t("connector.refreshFailed")),
              })
            }
          >
            <RefreshCwIcon
              className={refresh.isPending ? "animate-spin" : undefined}
              aria-hidden="true"
            />
            {t("connector.refresh")}
          </Button>
        ) : null
      }
    >
      {chats.isPending ? (
        <Skeleton className="h-16 w-full" />
      ) : list.length === 0 ? (
        <p className="rounded-md border border-dashed px-4 py-6 text-center text-sm text-muted-foreground">
          {t("connector.noChats")}
        </p>
      ) : (
        <ul aria-label={t("connector.chats")} className="divide-y rounded-md border">
          {list.map((chat) => {
            const name = chatTitle(t, chat.title, chat.connector_kind);
            return (
              <li
                key={chat.id}
                aria-label={name}
                className="flex items-center gap-3 px-3 py-2.5 sm:px-4"
              >
                <MessageCircleIcon
                  className="size-4 shrink-0 text-muted-foreground"
                  aria-hidden="true"
                />
                <div className="min-w-0 flex-1">
                  <p className="truncate text-sm font-medium">{name}</p>
                  <p className="flex min-w-0 flex-wrap gap-x-2 text-xs text-muted-foreground">
                    <span>
                      {CHAT_KIND[chat.kind] ? t(CHAT_KIND[chat.kind] as MessageKey) : chat.kind}
                    </span>
                    <span className="truncate font-mono">{chat.external_id}</span>
                    {chat.last_seen_at ? (
                      <RelativeTime
                        value={chat.last_seen_at}
                        locale={locale}
                        className="font-mono tabular"
                      />
                    ) : null}
                  </p>
                </div>
              </li>
            );
          })}
        </ul>
      )}
    </PageSection>
  );
}

function ConnectorSettingsSheet({
  orgId,
  connector: c,
  kind,
}: {
  orgId: string;
  connector: Connector;
  kind?: ConnectorKind;
}) {
  const t = useT();
  const [open, setOpen] = useState(false);
  const update = useUpdateConnector(c.id);
  const fields = kind ?? { name: c.kind, label: c.kind, fields: [], can_list_chats: false };

  return (
    <Sheet open={open} onOpenChange={setOpen}>
      <SheetTrigger asChild>
        <Button variant="ghost" size="icon-sm" aria-label={t("connector.settings")}>
          <Settings2Icon aria-hidden="true" />
        </Button>
      </SheetTrigger>
      <SheetContent className="w-full gap-0 sm:max-w-md">
        <SheetHeader className="border-b">
          <SheetTitle>{t("connector.settings")}</SheetTitle>
          <SheetDescription>{t("connector.settingsBody")}</SheetDescription>
        </SheetHeader>
        {open ? (
          <div className="min-h-0 flex-1 space-y-8 overflow-y-auto p-4">
            <ConnectorForm
              kind={fields}
              initial={{ name: c.name, config: c.config }}
              submitLabel={t("common.save")}
              pending={update.isPending}
              onSubmit={(values, form) =>
                update.mutate(values, {
                  onSuccess: () => {
                    toast.success(t("connector.saved"));
                    setOpen(false);
                  },
                  onError: (err) => {
                    if (
                      isApiError(err) &&
                      err.status === 422 &&
                      form.applyServerErrors(err.fields)
                    ) {
                      return;
                    }
                    form.setFormError(
                      isApiError(err) && err.status === 0 ? t("error.network") : t("error.generic"),
                    );
                  },
                })
              }
            />
            <DeleteConnector orgId={orgId} connector={c} />
          </div>
        ) : null}
      </SheetContent>
    </Sheet>
  );
}

/**
 * The proxy shape of a connection (CID-23): the AI that operates the account, and what reaches it.
 * Only the admins of its organization change them; every other member reads the same values
 * without controls.
 */
function DeliverySection({
  connector: c,
  canManage,
}: {
  connector: Connector;
  canManage: boolean;
}) {
  const t = useT();
  return (
    <PageSection
      layout="stacked"
      headingClassName="label-caps text-[0.72rem] text-muted-foreground"
      title={t("connector.delivery")}
    >
      <p className="text-sm text-muted-foreground">{t("connector.deliveryBody")}</p>
      {canManage ? <DeliveryForm connector={c} /> : <DeliverySummary connector={c} />}
    </PageSection>
  );
}

/**
 * The admin's form: the operator (an AI of the connection's organization), the delivery filters
 * (CID-27), how long the chat history is kept (CH-01) and the manners of what the AI sends: typing
 * first (TP-01b) and read receipts when it replies (TP-04b). Turning the history off deletes it, so
 * the form asks first (CH-03).
 */
function DeliveryForm({ connector: c }: { connector: Connector }) {
  const t = useT();
  const update = useUpdateConnector(c.id);
  const contacts = useContacts();
  const id = useId();
  const current = c.operator?.id ?? "";
  const [operatorId, setOperatorId] = useState(current);
  const [deliver, setDeliver] = useState<ConnectorDeliver>(c.deliver);
  const [mentionsOnly, setMentionsOnly] = useState(c.groups_mentions_only);
  const [historyDays, setHistoryDays] = useState(c.history_days);
  const [typing, setTyping] = useState(c.typing);
  const [readReceipts, setReadReceipts] = useState(c.read_receipts);
  const [confirmOff, setConfirmOff] = useState(false);
  const [historyError, setHistoryError] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [operatorError, setOperatorError] = useState<string | null>(null);
  const [deliverError, setDeliverError] = useState<string | null>(null);
  // The operator is an AI whose home is the connection's organization (ORG-07).
  const candidates = contacts.data
    ? allAIs(contacts.data).filter((a) => a.org_id === c.org_id)
    : [];
  const missing = current !== "" && !candidates.some((a) => a.intelligence.id === current);
  const dirty =
    operatorId !== current ||
    deliver !== c.deliver ||
    mentionsOnly !== c.groups_mentions_only ||
    historyDays !== c.history_days ||
    typing !== c.typing ||
    readReceipts !== c.read_receipts;
  const operatorField = `${id}-operator`;
  const deliverField = `${id}-deliver`;
  const mentionsField = `${id}-mentions`;
  const historyField = `${id}-history`;
  const typingField = `${id}-typing`;
  const receiptsField = `${id}-receipts`;

  const save = () => {
    if (!dirty || update.isPending) return;
    if (historyTurnsOff(c.history_days, historyDays)) {
      setConfirmOff(true);
      return;
    }
    send();
  };

  const send = () => {
    setError(null);
    setOperatorError(null);
    setDeliverError(null);
    setHistoryError(null);
    // Only the changed fields go: the server leaves an absent one alone.
    const req: UpdateConnectorRequest = {};
    if (operatorId !== current) req.operator_id = operatorId;
    if (deliver !== c.deliver) req.deliver = deliver;
    if (mentionsOnly !== c.groups_mentions_only) req.groups_mentions_only = mentionsOnly;
    if (historyDays !== c.history_days) req.history_days = historyDays;
    if (typing !== c.typing) req.typing = typing;
    if (readReceipts !== c.read_receipts) req.read_receipts = readReceipts;
    update.mutate(req, {
      onSuccess: () => {
        setConfirmOff(false);
        toast.success(t("connector.deliverySaved"));
      },
      onError: (err) => {
        setConfirmOff(false);
        if (isApiError(err) && err.status === 422) {
          if (err.fields.history_days) {
            setHistoryError(err.fields.history_days);
            return;
          }
          if (err.fields.operator_id) {
            setOperatorError(err.fields.operator_id);
            return;
          }
          if (err.fields.deliver) {
            setDeliverError(err.fields.deliver);
            return;
          }
        }
        setError(
          isApiError(err) && err.status === 403
            ? t("connector.operatorForbidden")
            : t("connector.deliveryFailed"),
        );
      },
    });
  };

  return (
    <div className="space-y-4">
      <FormAlert>{error}</FormAlert>
      {current === "" ? (
        <p
          role="note"
          className="rounded-md border border-tape-strong/40 bg-muted px-3 py-2 text-sm"
        >
          {t("connector.noOperatorHint")}
        </p>
      ) : null}
      {contacts.isPending || contacts.isError ? (
        <div className="space-y-1">
          <label htmlFor={operatorField} className="block text-sm font-medium">
            {t("connector.operatorPick")}
          </label>
          {contacts.isPending ? (
            <Skeleton className="h-9 w-full" />
          ) : (
            <p role="alert" className="text-sm text-destructive">
              {t("connector.aiLoadError")}
            </p>
          )}
        </div>
      ) : (
        <SelectControl
          id={operatorField}
          label={t("connector.operatorPick")}
          description={operatorError ? undefined : t("connector.operatorHint")}
          error={operatorError}
          value={operatorId}
          onChange={(e) => {
            setOperatorId(e.target.value);
            setOperatorError(null);
          }}
        >
          <option value="" disabled>
            {t("connector.operatorNone")}
          </option>
          {missing ? <option value={current}>{c.operator?.display_name ?? current}</option> : null}
          {candidates.map((a) => (
            <option key={a.intelligence.id} value={a.intelligence.id}>
              {a.intelligence.display_name} ({handleText(a.intelligence.handle)})
            </option>
          ))}
        </SelectControl>
      )}
      <SelectControl
        id={deliverField}
        label={t("connector.deliver")}
        description={deliverError ? undefined : t("connector.deliverHint")}
        error={deliverError}
        value={deliver}
        onChange={(e) => {
          setDeliver(e.target.value as ConnectorDeliver);
          setDeliverError(null);
        }}
      >
        {DELIVER_OPTIONS.map((value) => (
          <option key={value} value={value}>
            {t(DELIVER[value])}
          </option>
        ))}
      </SelectControl>
      <SwitchRow
        id={mentionsField}
        label={t("connector.mentionsOnly")}
        hint={t("connector.mentionsOnlyHint")}
        checked={mentionsOnly}
        onCheckedChange={setMentionsOnly}
        disabled={update.isPending}
      />
      <SelectControl
        id={historyField}
        label={t("connector.history")}
        description={historyError ? undefined : t("connector.historyHint")}
        error={historyError}
        value={String(historyDays)}
        onChange={(e) => {
          setHistoryDays(Number(e.target.value));
          setHistoryError(null);
        }}
      >
        {historyChoices(c.history_days).map((days) => (
          <option key={days} value={String(days)}>
            {historyLabel(t, days)}
          </option>
        ))}
      </SelectControl>
      <SwitchRow
        id={typingField}
        label={t("connector.typing")}
        hint={t("connector.typingHint")}
        checked={typing}
        onCheckedChange={setTyping}
        disabled={update.isPending}
      />
      <SwitchRow
        id={receiptsField}
        label={t("connector.readReceipts")}
        hint={t("connector.readReceiptsHint")}
        checked={readReceipts}
        onCheckedChange={setReadReceipts}
        disabled={update.isPending}
      />
      <div className="flex justify-end">
        <Button size="sm" disabled={!dirty || update.isPending} onClick={save}>
          {t("connector.saveDelivery")}
        </Button>
      </div>
      <ConfirmDialog
        open={confirmOff}
        onClose={() => setConfirmOff(false)}
        title={t("connector.historyOffTitle")}
        body={t("connector.historyOffBody")}
        confirmLabel={t("connector.historyOffConfirm")}
        pending={update.isPending}
        onConfirm={send}
      />
    </div>
  );
}

/** A setting that is on or off, with its label and what it does. */
function SwitchRow({
  id,
  label,
  hint,
  checked,
  onCheckedChange,
  disabled,
}: {
  id: string;
  label: string;
  hint: string;
  checked: boolean;
  onCheckedChange: (checked: boolean) => void;
  disabled: boolean;
}) {
  return (
    <div className="flex items-start justify-between gap-4 rounded-md border px-4 py-3">
      <span className="space-y-0.5">
        <label htmlFor={id} className="block text-sm font-medium">
          {label}
        </label>
        <span className="block text-xs text-muted-foreground">{hint}</span>
      </span>
      <Switch id={id} checked={checked} onCheckedChange={onCheckedChange} disabled={disabled} />
    </div>
  );
}

/** What the connection does, for a member who is not an admin of its organization: no controls (CID-23). */
function DeliverySummary({ connector: c }: { connector: Connector }) {
  const t = useT();
  return (
    <div className="space-y-3">
      {c.operator ? null : (
        <p
          role="note"
          className="rounded-md border border-tape-strong/40 bg-muted px-3 py-2 text-sm"
        >
          {t("connector.noOperatorReadOnly")}
        </p>
      )}
      <dl className="grid gap-3 text-sm sm:grid-cols-2">
        <div className="space-y-0.5">
          <dt className="text-xs font-medium text-muted-foreground">
            {t("connector.operatorPick")}
          </dt>
          <dd>
            {c.operator ? (
              <NamedSentence
                id={c.operator.id}
                name={c.operator.display_name}
                handle={c.operator.handle}
                sentence={(name, handle) =>
                  t("connector.operatorNamed", { name, handle: handle ?? "" })
                }
              />
            ) : (
              t("connector.noOperator")
            )}
          </dd>
        </div>
        <div className="space-y-0.5">
          <dt className="text-xs font-medium text-muted-foreground">{t("connector.deliver")}</dt>
          <dd>{t(DELIVER[c.deliver])}</dd>
        </div>
        <div className="space-y-0.5">
          <dt className="text-xs font-medium text-muted-foreground">
            {t("connector.mentionsOnly")}
          </dt>
          <dd>{c.groups_mentions_only ? t("common.yes") : t("common.no")}</dd>
        </div>
        <div className="space-y-0.5">
          <dt className="text-xs font-medium text-muted-foreground">{t("connector.history")}</dt>
          <dd>{historyLabel(t, c.history_days)}</dd>
        </div>
        <div className="space-y-0.5">
          <dt className="text-xs font-medium text-muted-foreground">{t("connector.typing")}</dt>
          <dd>{c.typing ? t("common.yes") : t("common.no")}</dd>
        </div>
        <div className="space-y-0.5">
          <dt className="text-xs font-medium text-muted-foreground">
            {t("connector.readReceipts")}
          </dt>
          <dd>{c.read_receipts ? t("common.yes") : t("common.no")}</dd>
        </div>
      </dl>
    </div>
  );
}

function DeleteConnector({ orgId, connector: c }: { orgId: string; connector: Connector }) {
  const t = useT();
  const navigate = useNavigate();
  const remove = useDeleteConnector();
  const [asking, setAsking] = useState(false);
  return (
    <div className="space-y-2 border-t pt-5">
      <p className="text-sm text-muted-foreground">{t("connector.deleteHint")}</p>
      <Button
        variant="outline"
        className="text-destructive hover:text-destructive"
        onClick={() => setAsking(true)}
      >
        {t("connector.delete")}
      </Button>
      <ConfirmDialog
        open={asking}
        onClose={() => setAsking(false)}
        title={t("connector.deleteTitle", { name: c.name })}
        body={t("connector.deleteBody")}
        confirmLabel={t("connector.delete")}
        pending={remove.isPending}
        onConfirm={() =>
          remove.mutate(c.id, {
            onSuccess: () => {
              toast(t("connector.deleted", { name: c.name }));
              void navigate({ to: "/orgs/$orgId/connections", params: { orgId } });
            },
            onError: () => toast.error(t("connector.deleteFailed")),
          })
        }
      />
    </div>
  );
}
