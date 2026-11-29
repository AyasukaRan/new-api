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
import { useQueryClient } from '@tanstack/react-query'
import { Globe, Plus, Trash2 } from 'lucide-react'
import { useFieldArray, useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { z } from 'zod'

import { EmptyState } from '@/components/empty-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  Form,
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'

import { SettingsForm } from '../components/settings-form-layout'
import { SettingsPageFormActions } from '../components/settings-page-context'
import { SettingsSection } from '../components/settings-section'
import { useResetForm } from '../hooks/use-reset-form'
import { useUpdateOption } from '../hooks/use-update-option'

type IngressNamesForm = { hosts: { host: string; name: string }[] }

function IngressNamesEditor(props: { hosts: IngressNamesForm['hosts'] }) {
  const { t } = useTranslation()
  const update = useUpdateOption()
  const queryClient = useQueryClient()
  const message = t('Invalid request ingress Host names')
  const schema = z
    .object({
      hosts: z
        .array(
          z.object({
            host: z
              .string()
              .trim()
              .min(1, message)
              .max(260, message)
              .refine((host) => !/[\s/?#@\\]/.test(host), message),
            name: z
              .string()
              .trim()
              .min(1, message)
              .refine(
                (name) =>
                  [...name].length <= 80 &&
                  [...name].every(
                    (char) =>
                      char.charCodeAt(0) >= 32 && char.charCodeAt(0) !== 127
                  ),
                message
              ),
          })
        )
        .max(100, message),
    })
    .superRefine((data, context) => {
      const seen = new Set<string>()
      for (const [index, row] of data.hosts.entries()) {
        const host = row.host.toLowerCase().replace(/\.(?=:|$)/, '')
        if (seen.has(host)) {
          context.addIssue({
            code: 'custom',
            message: t('Each Host can only have one display name'),
            path: ['hosts', index, 'host'],
          })
        }
        seen.add(host)
      }
    })
  const form = useForm<IngressNamesForm>({
    resolver: zodResolver(schema),
    defaultValues: { hosts: props.hosts },
  })
  useResetForm(form, { hosts: props.hosts })
  const { isDirty, isSubmitting } = form.formState
  const handleSubmit = form.handleSubmit(async (data) => {
    try {
      await update.mutateAsync({
        key: 'RequestIngressHostNames',
        value: JSON.stringify(
          Object.fromEntries(data.hosts.map((row) => [row.host, row.name]))
        ),
      })
      form.reset(data)
      void queryClient.invalidateQueries({ queryKey: ['logs'] })
    } catch {
      // useUpdateOption reports the error; keep the unsaved rows for correction.
    }
  })
  const rows = useFieldArray({ control: form.control, name: 'hosts' })
  const addRow = () => rows.append({ host: '', name: '' })
  return (
    <Form {...form}>
      <SettingsForm onSubmit={handleSubmit}>
        <SettingsPageFormActions
          onSave={handleSubmit}
          onReset={() => form.reset({ hosts: props.hosts })}
          isSaving={isSubmitting}
          isSaveDisabled={!isDirty}
          isResetDisabled={!isDirty}
        />
        <p className='text-muted-foreground text-sm'>
          {t(
            'Name the Host used to access the gateway. Include the port when present; do not enter a URL or path. Names are visible only to administrators.'
          )}
        </p>
        {rows.fields.length === 0 ? (
          <EmptyState
            icon={Globe}
            title={t('No ingress names configured')}
            description={t(
              'Logs display the recorded Host until a name is configured.'
            )}
            className='min-h-40'
            action={
              <Button
                type='button'
                variant='outline'
                size='sm'
                onClick={addRow}
                disabled={isSubmitting}
              >
                <Plus />
                {t('Add Host')}
              </Button>
            }
          />
        ) : (
          <div className='space-y-3'>
            {rows.fields.map((row, index) => (
              <div
                key={row.id}
                className='grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-start gap-3 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto]'
              >
                <FormField
                  control={form.control}
                  name={`hosts.${index}.host`}
                  render={({ field }) => (
                    <FormItem className='min-w-0 max-sm:col-span-2'>
                      <FormLabel>{t('Ingress Host')}</FormLabel>
                      <FormControl>
                        <Input
                          {...field}
                          className='font-mono text-xs'
                          placeholder='api.example.com:8079'
                          autoCapitalize='none'
                          autoCorrect='off'
                          spellCheck={false}
                          disabled={isSubmitting}
                        />
                      </FormControl>
                      <FormMessage />
                    </FormItem>
                  )}
                />
                <FormField
                  control={form.control}
                  name={`hosts.${index}.name`}
                  render={({ field }) => (
                    <FormItem className='min-w-0'>
                      <FormLabel>{t('Display Name')}</FormLabel>
                      <FormControl>
                        <Input {...field} disabled={isSubmitting} />
                      </FormControl>
                      <FormMessage />
                    </FormItem>
                  )}
                />
                <Button
                  type='button'
                  variant='ghost'
                  size='icon'
                  className='mt-6'
                  aria-label={t('Remove Host')}
                  disabled={isSubmitting}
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
              disabled={isSubmitting || rows.fields.length >= 100}
            >
              <Plus />
              {t('Add Host')}
            </Button>
          </div>
        )}
        {form.formState.errors.hosts?.root?.message && (
          <Alert variant='destructive'>
            <AlertDescription>
              {form.formState.errors.hosts.root.message}
            </AlertDescription>
          </Alert>
        )}
      </SettingsForm>
    </Form>
  )
}

export function RequestIngressSection(props: { value?: string }) {
  const { t } = useTranslation()
  let hosts: IngressNamesForm['hosts'] | null = null
  try {
    const parsed: unknown = JSON.parse(props.value || '{}')
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
      const entries = Object.entries(parsed)
      if (
        entries.every(
          ([host, name]) =>
            host.trim() && typeof name === 'string' && name.trim()
        )
      ) {
        hosts = entries.map(([host, name]) => ({ host, name: name as string }))
      }
    }
  } catch {
    /* Preserve unreadable configuration rather than overwriting it. */
  }
  return (
    <SettingsSection title={t('Request ingress')}>
      {hosts === null ? (
        <>
          <SettingsPageFormActions onSave={() => undefined} isSaveDisabled />
          <Alert variant='destructive'>
            <AlertDescription>
              {t('Saved ingress names could not be read.')}
            </AlertDescription>
          </Alert>
        </>
      ) : (
        <IngressNamesEditor hosts={hosts} />
      )}
    </SettingsSection>
  )
}
