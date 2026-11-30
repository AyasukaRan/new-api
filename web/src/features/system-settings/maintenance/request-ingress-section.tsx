/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { zodResolver } from '@hookform/resolvers/zod'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Globe, Plus, Server, Trash2 } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { useFieldArray, useForm, useWatch, type Control } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { z } from 'zod'

import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { FieldSet, FieldLegend } from '@/components/ui/field'
import {
  Form,
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Separator } from '@/components/ui/separator'
import { getNodeOptions } from '@/features/system-info/api'

import { SettingsForm } from '../components/settings-form-layout'
import { SettingsPageFormActions } from '../components/settings-page-context'
import { SettingsSection } from '../components/settings-section'
import { useUpdateOption } from '../hooks/use-update-option'

type DisplayNameRow = { identifier: string; name: string; locationIP?: string }
type IngressNamesForm = { hosts: DisplayNameRow[]; nodes: DisplayNameRow[] }

function ingressOptionValues(data: IngressNamesForm) {
  return {
    RequestIngressHostNames: JSON.stringify(
      Object.fromEntries(
        data.hosts
          .filter((row) => row.name)
          .map((row) => [row.identifier, row.name])
      )
    ),
    RequestIngressHostLocationIPs: JSON.stringify(
      Object.fromEntries(
        data.hosts
          .filter((row) => row.locationIP)
          .map((row) => [row.identifier, row.locationIP])
      )
    ),
    NodeDisplayNames: JSON.stringify(
      Object.fromEntries(data.nodes.map((row) => [row.identifier, row.name]))
    ),
  }
}

function ingressFormValues(
  options: ReturnType<typeof ingressOptionValues>
): IngressNamesForm | null {
  const names = parseDisplayNames(options.RequestIngressHostNames)
  const locations = parseDisplayNames(options.RequestIngressHostLocationIPs)
  const nodes = parseDisplayNames(options.NodeDisplayNames)
  if (!names || !locations || !nodes) return null
  const hosts = new Map(
    names.map((row) => [row.identifier, { ...row, locationIP: '' }])
  )
  for (const row of locations) {
    const existing = hosts.get(row.identifier)
    hosts.set(row.identifier, {
      identifier: row.identifier,
      name: existing?.name ?? '',
      locationIP: row.name,
    })
  }
  return { hosts: [...hosts.values()], nodes }
}

function parseDisplayNames(value?: string): DisplayNameRow[] | null {
  try {
    const parsed: unknown = JSON.parse(value || '{}')
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
      const entries = Object.entries(parsed)
      if (
        entries.every(
          ([key, name]) => key.trim() && typeof name === 'string' && name.trim()
        )
      ) {
        return entries.map(([identifier, name]) => ({
          identifier,
          name: name as string,
        }))
      }
    }
  } catch {
    /* Preserve unreadable configuration rather than overwriting it. */
  }
  return null
}

function DisplayNameRows(props: {
  control: Control<IngressNamesForm>
  kind: 'hosts' | 'nodes'
  disabled: boolean
  nodeIds?: string[]
}) {
  const { t } = useTranslation()
  const rows = useFieldArray({ control: props.control, name: props.kind })
  const node = props.kind === 'nodes'
  const values = useWatch({ control: props.control, name: props.kind })
  const selectedIds = new Set(
    values.map((row) => row.identifier).filter(Boolean)
  )
  const nodeIds = [...new Set([...(props.nodeIds ?? []), ...selectedIds])]
  const canAdd = !node || nodeIds.some((id) => !selectedIds.has(id))
  const addLabel = node ? t('Add node') : t('Add Host')
  const addRow = () =>
    rows.append({
      identifier: '',
      name: '',
      ...(!node ? { locationIP: '' } : {}),
    })
  if (rows.fields.length === 0) {
    return (
      <EmptyState
        icon={node ? Server : Globe}
        title={
          node
            ? t('No node names configured')
            : t('No ingress names configured')
        }
        description={
          node
            ? t('Logs use the default node names until a name is configured.')
            : t('Logs display the recorded Host until a name is configured.')
        }
        className='min-h-40'
        action={
          <Button
            type='button'
            variant='outline'
            size='sm'
            onClick={addRow}
            disabled={props.disabled || !canAdd}
          >
            <Plus />
            {addLabel}
          </Button>
        }
      />
    )
  }
  return (
    <div className='space-y-3'>
      {rows.fields.map((row, index) => (
        <div
          key={row.id}
          className={
            node
              ? 'grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-start gap-3 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto]'
              : 'grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-start gap-3 lg:grid-cols-[minmax(0,1.3fr)_minmax(0,1fr)_minmax(0,1fr)_auto]'
          }
        >
          <FormField
            control={props.control}
            name={`${props.kind}.${index}.identifier`}
            render={({ field }) => (
              <FormItem
                className={
                  node
                    ? 'min-w-0 max-sm:col-span-2'
                    : 'min-w-0 max-lg:col-span-2'
                }
              >
                <FormLabel>{node ? t('Node ID') : t('Ingress Host')}</FormLabel>
                {node ? (
                  <Select
                    name={field.name}
                    value={field.value || null}
                    onValueChange={(value) => field.onChange(value ?? '')}
                    items={nodeIds
                      .filter(
                        (id) => id === field.value || !selectedIds.has(id)
                      )
                      .map((id) => ({ value: id, label: id }))}
                    disabled={props.disabled}
                  >
                    <FormControl>
                      <SelectTrigger
                        ref={field.ref}
                        onBlur={field.onBlur}
                        className='w-full min-w-0 font-mono text-xs'
                      >
                        <SelectValue placeholder={t('Node ID')} />
                      </SelectTrigger>
                    </FormControl>
                    <SelectContent alignItemWithTrigger={false}>
                      <SelectGroup>
                        {nodeIds
                          .filter(
                            (id) => id === field.value || !selectedIds.has(id)
                          )
                          .map((id) => (
                            <SelectItem key={id} value={id}>
                              <span className='min-w-0 truncate font-mono text-xs'>
                                {id}
                              </span>
                            </SelectItem>
                          ))}
                      </SelectGroup>
                    </SelectContent>
                  </Select>
                ) : (
                  <FormControl>
                    <Input
                      {...field}
                      className='font-mono text-xs'
                      placeholder='api.example.com:8079'
                      autoCapitalize='none'
                      autoCorrect='off'
                      spellCheck={false}
                      disabled={props.disabled}
                    />
                  </FormControl>
                )}
                <FormMessage />
              </FormItem>
            )}
          />
          <FormField
            control={props.control}
            name={`${props.kind}.${index}.name`}
            render={({ field }) => (
              <FormItem
                className={node ? 'min-w-0' : 'min-w-0 max-lg:col-span-2'}
              >
                <FormLabel>{t('Display Name')}</FormLabel>
                <FormControl>
                  <Input {...field} disabled={props.disabled} />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />
          {!node && (
            <FormField
              control={props.control}
              name={`hosts.${index}.locationIP`}
              render={({ field }) => (
                <FormItem className='min-w-0 max-sm:col-start-1'>
                  <FormLabel>{t('Location IP (optional)')}</FormLabel>
                  <FormControl>
                    <Input
                      {...field}
                      value={field.value ?? ''}
                      className='font-mono text-xs'
                      placeholder={t('Auto')}
                      autoCapitalize='none'
                      autoCorrect='off'
                      spellCheck={false}
                      disabled={props.disabled}
                    />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />
          )}
          <Button
            type='button'
            variant='ghost'
            size='icon'
            className='mt-6'
            aria-label={node ? t('Remove node') : t('Remove Host')}
            disabled={props.disabled}
            onClick={() => rows.remove(index)}
          >
            <Trash2 className='size-4' />
          </Button>
        </div>
      ))}
      <Button
        type='button'
        variant='outline'
        size='sm'
        onClick={addRow}
        disabled={props.disabled || !canAdd || rows.fields.length >= 100}
      >
        <Plus />
        {addLabel}
      </Button>
    </div>
  )
}

function IngressNamesEditor(props: { defaults: IngressNamesForm }) {
  const { t } = useTranslation()
  const update = useUpdateOption()
  const queryClient = useQueryClient()
  const nodeOptions = useQuery({
    queryKey: ['system-info', 'node-options'],
    queryFn: getNodeOptions,
    staleTime: 30_000,
    retry: false,
    meta: { errorToast: false },
  })
  // Option refetches must not overwrite the other mapping while either is being edited.
  const [saved, setSaved] = useState(props.defaults)
  const [savedOptions, setSavedOptions] = useState(() =>
    ingressOptionValues(props.defaults)
  )
  const hostError = t('Invalid request ingress Host names')
  const nodeError = t('Invalid node display names')
  const locationError = t('Invalid request ingress Host location IPs')
  const nameSchema = (message: string) =>
    z
      .string()
      .trim()
      .min(1, message)
      .refine(
        (name) => [...name].length <= 80 && !/\p{Cc}/u.test(name),
        message
      )
  const schema = z
    .object({
      hosts: z
        .array(
          z.object({
            identifier: z
              .string()
              .trim()
              .min(1, hostError)
              .max(260, hostError)
              .refine((host) => !/[\s/?#@\\]/.test(host), hostError),
            name: z
              .string()
              .trim()
              .refine(
                (name) => [...name].length <= 80 && !/\p{Cc}/u.test(name),
                hostError
              ),
            locationIP: z
              .string()
              .trim()
              .refine(
                (value) =>
                  !value ||
                  z.ipv4().safeParse(value).success ||
                  z.ipv6().safeParse(value).success,
                locationError
              )
              .optional(),
          })
        )
        .max(100, hostError),
      nodes: z
        .array(
          z.object({
            identifier: z
              .string()
              .trim()
              .min(1, nodeError)
              .refine(
                (node) =>
                  new TextEncoder().encode(node).length <= 256 &&
                  !/\p{Cc}/u.test(node),
                nodeError
              ),
            name: nameSchema(nodeError),
          })
        )
        .max(100, nodeError),
    })
    .superRefine((data, context) => {
      for (const kind of ['hosts', 'nodes'] as const) {
        const seen = new Set<string>()
        for (const [index, row] of data[kind].entries()) {
          if (kind === 'hosts' && !row.name && !data.hosts[index].locationIP) {
            context.addIssue({
              code: 'custom',
              message: t('Enter a display name or location IP'),
              path: [kind, index, 'name'],
            })
          }
          const key =
            kind === 'hosts'
              ? row.identifier.toLowerCase().replace(/\.(?=:|$)/, '')
              : row.identifier
          if (seen.has(key)) {
            context.addIssue({
              code: 'custom',
              message:
                kind === 'hosts'
                  ? t('Each Host can only have one display name')
                  : t('Each node can only have one display name'),
              path: [kind, index, 'identifier'],
            })
          }
          seen.add(key)
        }
      }
    })
  const form = useForm<IngressNamesForm>({
    resolver: zodResolver(schema),
    defaultValues: saved,
  })
  const { isDirty, isSubmitting } = form.formState
  const serializedDefaults = JSON.stringify(props.defaults)
  const lastSeenDefaults = useRef(serializedDefaults)
  useEffect(() => {
    if (lastSeenDefaults.current === serializedDefaults) return
    lastSeenDefaults.current = serializedDefaults
    if (isDirty || isSubmitting) return
    setSaved(props.defaults)
    setSavedOptions(ingressOptionValues(props.defaults))
    form.reset(props.defaults)
  }, [serializedDefaults, props.defaults, isDirty, isSubmitting, form])
  const handleSubmit = form.handleSubmit(async (data) => {
    try {
      const options = ingressOptionValues(data)
      const nextSaved = { ...savedOptions }
      for (const key of [
        'RequestIngressHostNames',
        'RequestIngressHostLocationIPs',
        'NodeDisplayNames',
      ] as const) {
        if (options[key] === nextSaved[key]) continue
        await update.mutateAsync({
          key,
          value: options[key],
        })
        nextSaved[key] = options[key]
        setSavedOptions({ ...nextSaved })
        setSaved(ingressFormValues(nextSaved) ?? data)
        void queryClient.invalidateQueries({ queryKey: ['logs'] })
        void queryClient.invalidateQueries({
          queryKey: ['dashboard', 'request-origins'],
        })
      }
      // Wait for the final snapshot so an earlier option response cannot restore old names.
      await queryClient.invalidateQueries({ queryKey: ['system-options'] })
      form.reset(data)
    } catch {
      // Keep drafts after partial failure; retry only the mappings not already saved.
    }
  })
  return (
    <Form {...form}>
      <SettingsForm onSubmit={handleSubmit}>
        <SettingsPageFormActions
          onSave={handleSubmit}
          onReset={() => form.reset(saved)}
          isSaving={isSubmitting}
          isSaveDisabled={!isDirty}
          isResetDisabled={!isDirty}
        />
        <FieldSet>
          <FieldLegend>{t('Request ingress')}</FieldLegend>
          <p className='text-muted-foreground text-sm'>
            {t(
              'Name the Host used to access the gateway. Include the port when present; do not enter a URL or path. Names are visible only to administrators.'
            )}
          </p>
          <p className='text-muted-foreground text-sm'>
            {t(
              'Location IP only changes the map location. Leave it empty to locate the Host automatically; for a CDN, enter the gateway public IP.'
            )}
          </p>
          <DisplayNameRows
            control={form.control}
            kind='hosts'
            disabled={isSubmitting}
          />
          {form.formState.errors.hosts?.root?.message && (
            <Alert variant='destructive'>
              <AlertDescription>
                {form.formState.errors.hosts.root.message}
              </AlertDescription>
            </Alert>
          )}
        </FieldSet>
        <Separator />
        <FieldSet>
          <FieldLegend>{t('Node display names')}</FieldLegend>
          <p className='text-muted-foreground text-sm'>
            {t(
              'Name processing nodes without changing their IDs. Names are visible only to administrators.'
            )}
          </p>
          {nodeOptions.isLoading && (
            <p role='status' className='text-muted-foreground text-sm'>
              {t('Loading...')}
            </p>
          )}
          {nodeOptions.isError && (
            <ErrorState
              title={t('We could not load instances.')}
              onRetry={() => void nodeOptions.refetch()}
              className='min-h-32 py-3'
            />
          )}
          <DisplayNameRows
            control={form.control}
            nodeIds={[
              ...(nodeOptions.data ?? []),
              ...saved.nodes.map((row) => row.identifier),
            ]}
            kind='nodes'
            disabled={isSubmitting}
          />
          {form.formState.errors.nodes?.root?.message && (
            <Alert variant='destructive'>
              <AlertDescription>
                {form.formState.errors.nodes.root.message}
              </AlertDescription>
            </Alert>
          )}
        </FieldSet>
      </SettingsForm>
    </Form>
  )
}

export function RequestIngressSection(props: {
  value?: string
  nodeNames?: string
  locationIPs?: string
}) {
  const { t } = useTranslation()
  const defaults = ingressFormValues({
    RequestIngressHostNames: props.value || '{}',
    RequestIngressHostLocationIPs: props.locationIPs || '{}',
    NodeDisplayNames: props.nodeNames || '{}',
  })
  return (
    <SettingsSection title={t('Request ingress')}>
      {defaults === null ? (
        <>
          <SettingsPageFormActions onSave={() => undefined} isSaveDisabled />
          <Alert variant='destructive'>
            <AlertDescription>
              {t('Saved ingress configuration could not be read.')}
            </AlertDescription>
          </Alert>
        </>
      ) : (
        <IngressNamesEditor defaults={defaults} />
      )}
    </SettingsSection>
  )
}
