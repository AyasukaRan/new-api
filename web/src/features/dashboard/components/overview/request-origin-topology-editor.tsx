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
import { ArrowRight, MapPin, Network, Plus, Trash2 } from 'lucide-react'
import { nanoid } from 'nanoid'
import { lazy, Suspense, useId, useState } from 'react'
import { useFieldArray, useForm, useWatch } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { z } from 'zod'

import { Dialog } from '@/components/dialog'
import { EmptyState } from '@/components/empty-state'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { getServerErrorMessage } from '@/lib/server-error-message'

import {
  requestOriginTopologySchema,
  type RequestOriginTopology,
} from '../../lib/request-origin-topology'

const RequestRouteCanvas = lazy(() =>
  import('./request-route-canvas').then((module) => ({
    default: module.RequestRouteCanvas,
  }))
)

const editorSchema = z.object({
  nodes: z.array(
    z.object({
      id: z.string(),
      name: z.string().trim().min(1),
      kind: z.enum(['ingress', 'relay', 'processor']),
      nodeId: z.string(),
      hosts: z.string(),
      locationMode: z.enum(['auto', 'manual', 'logical']),
      position: requestOriginTopologySchema.shape.nodes.element.shape.position,
      countryCode: z.string(),
      latitude: z.string(),
      longitude: z.string(),
    })
  ),
  edges: requestOriginTopologySchema.shape.edges,
})

type EditorValues = z.infer<typeof editorSchema>

function topologyFromDraft(draft: EditorValues): RequestOriginTopology {
  return {
    nodes: draft.nodes.map((node) => ({
      id: node.id,
      name: node.name,
      kind: node.kind,
      hosts: node.hosts
        .split(',')
        .map((host) => host.trim())
        .filter(Boolean),
      nodeId: node.nodeId,
      locationMode: node.locationMode,
      position: node.position,
      location:
        node.locationMode === 'manual'
          ? {
              country_code: node.countryCode.trim().toUpperCase(),
              country: '',
              region: '',
              city: '',
              latitude: node.latitude.trim()
                ? Number(node.latitude)
                : Number.NaN,
              longitude: node.longitude.trim()
                ? Number(node.longitude)
                : Number.NaN,
            }
          : undefined,
    })),
    edges: draft.edges,
  }
}

function topologyDraft(topology: RequestOriginTopology): EditorValues {
  return {
    nodes: topology.nodes.map((node) => ({
      ...node,
      hosts: node.hosts.join(', '),
      countryCode: node.location?.country_code ?? '',
      latitude: node.location ? String(node.location.latitude) : '',
      longitude: node.location ? String(node.location.longitude) : '',
    })),
    edges: topology.edges,
  }
}

export function RequestOriginTopologyEditor(props: {
  topology: RequestOriginTopology
  writable: boolean
  onChange: (topology: RequestOriginTopology) => Promise<void>
}) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const [view, setView] = useState<'canvas' | 'details'>('canvas')
  const formId = useId()
  const form = useForm<EditorValues>({
    resolver: zodResolver(editorSchema),
    defaultValues: topologyDraft(props.topology),
  })
  const nodes = useFieldArray({
    control: form.control,
    name: 'nodes',
    keyName: 'formKey',
  })
  const edges = useFieldArray({
    control: form.control,
    name: 'edges',
    keyName: 'formKey',
  })
  const values = useWatch({ control: form.control })
  const save = async (draft: EditorValues) => {
    if (!props.writable) return
    form.clearErrors('root')
    const result = requestOriginTopologySchema.safeParse(
      topologyFromDraft(draft)
    )
    if (!result.success) {
      setView('details')
      form.setError('root', {
        message: t(
          'Check node names, unique Hosts, coordinates and link endpoints.'
        ),
      })
      return
    }
    try {
      await props.onChange(result.data)
      setOpen(false)
    } catch (error) {
      form.setError('root', {
        message: getServerErrorMessage(error, t('Save failed, please retry')),
      })
    }
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (form.formState.isSubmitting) return
        if (next) {
          form.reset(topologyDraft(props.topology))
          setView('canvas')
        }
        setOpen(next)
      }}
      title={props.writable ? t('Edit base topology') : t('Base topology')}
      description={
        props.writable
          ? t('Shared map topology. Saving does not change request routing.')
          : t('Request topology is read-only.')
      }
      showCloseButton={!form.formState.isSubmitting}
      trigger={
        <Button variant='ghost' size='sm' className='h-7 gap-1.5 text-xs'>
          <Network className='size-3.5' />
          {t('Base topology')}
        </Button>
      }
      contentClassName='sm:max-w-6xl'
      footer={
        <>
          <Button
            variant='outline'
            disabled={form.formState.isSubmitting}
            onClick={() => setOpen(false)}
          >
            {props.writable ? t('Cancel') : t('Close')}
          </Button>
          {props.writable && (
            <Button
              type='submit'
              form={formId}
              disabled={form.formState.isSubmitting}
            >
              {form.formState.isSubmitting ? t('Saving...') : t('Save changes')}
            </Button>
          )}
        </>
      }
    >
      <ToggleGroup
        size='sm'
        value={[view]}
        aria-label={t('Base topology')}
        onValueChange={([value]) => {
          if (value === 'canvas' || value === 'details') setView(value)
        }}
      >
        <ToggleGroupItem value='canvas'>{t('Route canvas')}</ToggleGroupItem>
        <ToggleGroupItem value='details'>{t('Details')}</ToggleGroupItem>
      </ToggleGroup>
      <form
        id={formId}
        onSubmit={form.handleSubmit(save, () => setView('details'))}
        className='mt-3 space-y-6'
      >
        {view === 'canvas' && (
          <Suspense fallback={<LoadingState />}>
            <RequestRouteCanvas
              topology={topologyFromDraft(form.getValues())}
              readOnly={!props.writable || form.formState.isSubmitting}
              onTopologyChange={(next) => {
                form.setValue('edges', next.edges, { shouldDirty: true })
                const current = form.getValues('nodes')
                for (const node of next.nodes) {
                  const index = current.findIndex(
                    (entry) => entry.id === node.id
                  )
                  if (index >= 0) {
                    form.setValue(`nodes.${index}.position`, node.position, {
                      shouldDirty: true,
                    })
                  }
                }
              }}
            />
          </Suspense>
        )}
        {view === 'details' && (
          <fieldset
            disabled={!props.writable || form.formState.isSubmitting}
            className='space-y-6'
          >
            <section className='space-y-3' aria-label={t('Nodes')}>
              <div className='flex items-center justify-between'>
                <h3 className='text-sm font-semibold'>{t('Nodes')}</h3>
                <Button
                  type='button'
                  variant='outline'
                  size='sm'
                  disabled={nodes.fields.length >= 48}
                  onClick={() =>
                    nodes.append({
                      id: nanoid(12),
                      name: '',
                      kind: 'ingress',
                      hosts: '',
                      nodeId: '',
                      locationMode: 'auto',
                      countryCode: '',
                      latitude: '',
                      longitude: '',
                    })
                  }
                >
                  <Plus className='size-3.5' />
                  {t('Add node')}
                </Button>
              </div>
              {nodes.fields.length === 0 && (
                <EmptyState
                  icon={Network}
                  className='min-h-0 py-5'
                  title={t('No topology nodes')}
                />
              )}
              <div className='grid gap-3 md:grid-cols-2'>
                {nodes.fields.map((node, index) => (
                  <fieldset
                    key={node.formKey}
                    className='bg-muted/25 min-w-0 space-y-2 rounded-xl border p-3'
                  >
                    <legend className='sr-only'>
                      {t('Node')} {index + 1}
                    </legend>
                    <div className='flex items-center gap-2'>
                      <Input
                        {...form.register(`nodes.${index}.name`)}
                        aria-label={t('Node name')}
                        placeholder={t('Node name')}
                        required
                        maxLength={80}
                      />
                      <NativeSelect
                        className='w-28 shrink-0'
                        {...form.register(`nodes.${index}.kind`)}
                        aria-label={t('Node type')}
                      >
                        <NativeSelectOption value='ingress'>
                          {t('Ingress')}
                        </NativeSelectOption>
                        <NativeSelectOption value='relay'>
                          {t('Relay')}
                        </NativeSelectOption>
                        <NativeSelectOption value='processor'>
                          {t('Processing node')}
                        </NativeSelectOption>
                      </NativeSelect>
                      <Button
                        type='button'
                        variant='ghost'
                        size='icon'
                        className='size-7 shrink-0'
                        aria-label={t('Delete node')}
                        onClick={() => {
                          form.setValue(
                            'edges',
                            form
                              .getValues('edges')
                              .filter(
                                (edge) =>
                                  edge.source !== node.id &&
                                  edge.target !== node.id
                              )
                          )
                          nodes.remove(index)
                        }}
                      >
                        <Trash2 className='size-3.5' />
                      </Button>
                    </div>
                    <Input
                      {...form.register(`nodes.${index}.hosts`)}
                      aria-label={t('Matching Hosts')}
                      placeholder={t('Matching Hosts, separated by commas')}
                    />
                    {values.nodes?.[index]?.kind === 'processor' && (
                      <Input
                        {...form.register(`nodes.${index}.nodeId`)}
                        aria-label={t('Node ID')}
                        placeholder={t('Node ID')}
                      />
                    )}
                    <div className='flex items-center gap-2'>
                      <MapPin className='text-muted-foreground size-3.5 shrink-0' />
                      <NativeSelect
                        className='w-full'
                        {...form.register(`nodes.${index}.locationMode`)}
                        aria-label={t('Map location')}
                      >
                        <NativeSelectOption value='auto'>
                          {t('Use ingress location')}
                        </NativeSelectOption>
                        <NativeSelectOption value='manual'>
                          {t('Set coordinates')}
                        </NativeSelectOption>
                        <NativeSelectOption value='logical'>
                          {t('Logical node only')}
                        </NativeSelectOption>
                      </NativeSelect>
                    </div>
                    {values.nodes?.[index]?.locationMode === 'manual' && (
                      <div className='grid grid-cols-[4.5rem_1fr_1fr] gap-2'>
                        <Input
                          {...form.register(`nodes.${index}.countryCode`)}
                          aria-label={t('Country code')}
                          placeholder='CN'
                          maxLength={2}
                        />
                        <Input
                          {...form.register(`nodes.${index}.latitude`)}
                          aria-label={t('Latitude')}
                          placeholder={t('Latitude')}
                          type='number'
                          step='any'
                          min={-90}
                          max={90}
                          required
                        />
                        <Input
                          {...form.register(`nodes.${index}.longitude`)}
                          aria-label={t('Longitude')}
                          placeholder={t('Longitude')}
                          type='number'
                          step='any'
                          min={-180}
                          max={180}
                          required
                        />
                      </div>
                    )}
                  </fieldset>
                ))}
              </div>
            </section>
            <section className='space-y-3' aria-label={t('Links')}>
              <div className='flex items-center justify-between'>
                <h3 className='text-sm font-semibold'>{t('Links')}</h3>
                <Button
                  type='button'
                  variant='outline'
                  size='sm'
                  disabled={
                    nodes.fields.length < 2 || edges.fields.length >= 96
                  }
                  onClick={() =>
                    edges.append({
                      id: nanoid(12),
                      source: nodes.fields[0].id,
                      target: nodes.fields[1].id,
                      kind: 'forward',
                      label: '',
                    })
                  }
                >
                  <Plus className='size-3.5' />
                  {t('Add link')}
                </Button>
              </div>
              {edges.fields.map((edge, index) => (
                <div
                  key={edge.formKey}
                  className='bg-muted/25 flex flex-wrap items-center gap-2 rounded-xl border p-3'
                >
                  <NativeSelect
                    className='min-w-24 flex-1'
                    {...form.register(`edges.${index}.source`)}
                    aria-label={t('Source node')}
                  >
                    {values.nodes?.map((node) => (
                      <NativeSelectOption key={node.id} value={node.id}>
                        {node.name || t('Unnamed node')}
                      </NativeSelectOption>
                    ))}
                  </NativeSelect>
                  <ArrowRight className='text-muted-foreground size-3.5 shrink-0' />
                  <NativeSelect
                    className='min-w-24 flex-1'
                    {...form.register(`edges.${index}.target`)}
                    aria-label={t('Target node')}
                  >
                    {values.nodes?.map((node) => (
                      <NativeSelectOption key={node.id} value={node.id}>
                        {node.name || t('Unnamed node')}
                      </NativeSelectOption>
                    ))}
                  </NativeSelect>
                  <NativeSelect
                    className='w-40'
                    {...form.register(`edges.${index}.kind`)}
                    aria-label={t('Link type')}
                  >
                    <NativeSelectOption value='forward'>
                      {t('Configured forwarding')}
                    </NativeSelectOption>
                    <NativeSelectOption value='config_sync'>
                      {t('Configuration sync')}
                    </NativeSelectOption>
                    <NativeSelectOption value='usage_sync'>
                      {t('Logs and usage sync')}
                    </NativeSelectOption>
                  </NativeSelect>
                  <Input
                    className='min-w-24 flex-1'
                    {...form.register(`edges.${index}.label`)}
                    aria-label={t('Link label')}
                    placeholder={t('Link label')}
                    maxLength={80}
                  />
                  <Button
                    type='button'
                    variant='ghost'
                    size='icon'
                    className='size-7 shrink-0'
                    aria-label={t('Delete link')}
                    onClick={() => edges.remove(index)}
                  >
                    <Trash2 className='size-3.5' />
                  </Button>
                </div>
              ))}
            </section>
          </fieldset>
        )}
        {form.formState.errors.root && (
          <p role='alert' className='text-destructive text-sm'>
            {form.formState.errors.root.message}
          </p>
        )}
      </form>
    </Dialog>
  )
}
