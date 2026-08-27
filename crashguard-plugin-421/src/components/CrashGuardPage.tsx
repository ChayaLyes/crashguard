import * as React from 'react';
import { useState, useEffect } from 'react';
import {
  DocumentTitle,
  ListPageHeader,
  useK8sWatchResource,
  k8sPatch,
} from '@openshift-console/dynamic-plugin-sdk';
import type { K8sResourceCommon, K8sModel } from '@openshift-console/dynamic-plugin-sdk';
import { useTranslation } from 'react-i18next';
import {
  Card, CardBody, CardTitle, Gallery, GalleryItem, PageSection, Title,
  Button, Switch, FormSelect, FormSelectOption, Flex, FlexItem, Label,
} from '@patternfly/react-core';
import { SyncAltIcon, ExternalLinkAltIcon, UndoIcon, FilterIcon } from '@patternfly/react-icons';

interface CrashTarget {
  namespace: string;
  pod?: string;
  deployment: string;
  agePod?: string;
  restarts?: number;
  sousSeuil?: boolean;
  dejaScale?: boolean;
  replicasActuels?: number;
  replicasOrigine?: number;
}

interface ActionDemandee {
  id: string;
  type: string;
  namespace: string;
  deployment: string;
  demandeeA: string;
}

interface EntreeHistorique {
  actionID?: string;
  type: string;
  namespace: string;
  deployment: string;
  date: string;
  statut: string;
  message?: string;
}

interface CrashGuardResource extends K8sResourceCommon {
  spec?: {
    scanInterval?: string;
    scaleToZero?: boolean;
    crashLoopingFor?: string;
    actionsDemandees?: ActionDemandee[];
    excludedNamespaces?: string[];
  };
  status?: {
    podsTotalCluster?: number;
    podsDetectes?: number;
    podsRetenus?: number;
    lastScanTime?: string;
    dureeScan?: string;
    cronSchedule?: string;
    cibles?: CrashTarget[];
    historique?: EntreeHistorique[];
  };
}

const CrashGuardModel: K8sModel = {
  apiGroup: 'ops.neutronit.io',
  apiVersion: 'v1alpha1',
  kind: 'CrashGuard',
  plural: 'crashguards',
  abbr: 'CG',
  label: 'CrashGuard',
  labelPlural: 'CrashGuards',
};

const CrashGuardPage: React.FC = () => {
  const { t } = useTranslation('plugin__crashguard-plugin');
  const [isScanning, setIsScanning] = useState(false);
  const [nsFiltre, setNsFiltre] = useState<string>('__tous__');
  const [nsAExclure, setNsAExclure] = useState<string>('');
  const [crashThreshold, setCrashThreshold] = useState<string>('0s');

  // CRD cluster-scoped : pas de namespace dans le watch.
  const [data, loaded, loadError] = useK8sWatchResource<CrashGuardResource[]>({
    groupVersionKind: { group: 'ops.neutronit.io', version: 'v1alpha1', kind: 'CrashGuard' },
    isList: true,
  });

  // Tous les namespaces du cluster, pour la liste d exclusion.
  const [nsList] = useK8sWatchResource<K8sResourceCommon[]>({
    groupVersionKind: { version: 'v1', kind: 'Namespace' },
    isList: true,
  });

  // Watch temps reel sur les pods : le tableau se met a jour des qu un pod
  // passe en CrashLoopBackOff, sans attendre le prochain scan du CronJob.
  const [podsCluster] = useK8sWatchResource<any[]>({
    groupVersionKind: { version: 'v1', kind: 'Pod' },
    isList: true,
  });

  const cr = data && data[0];
  const status = cr?.status || {};
  const spec = cr?.spec || {};
  const toutesCibles = status.cibles || [];
  const historique = status.historique || [];

  const enAnomalie = toutesCibles.filter((c) => !c.dejaScale);
  const dejaScales = toutesCibles.filter((c) => c.dejaScale);
  const seuilOptions = [
    { value: '0s', label: 'Aucun filtre' },
    { value: '1m', label: '1 minute' },
    { value: '5m', label: '5 minutes' },
    { value: '15m', label: '15 minutes' },
    { value: '30m', label: '30 minutes' },
    { value: '1h', label: '1 heure' },
    { value: '2h', label: '2 heures' },
    { value: '6h', label: '6 heures' },
    { value: '24h', label: '24 heures' },
    { value: '168h', label: '7 jours' },
  ];

  const intervalOptions = [
    { value: '1m', label: '1 minute' },
    { value: '5m', label: '5 minutes' },
    { value: '10m', label: '10 minutes' },
    { value: '15m', label: '15 minutes' },
    { value: '30m', label: '30 minutes' },
    { value: '1h', label: '1 heure' },
    { value: '6h', label: '6 heures' },
    { value: '24h', label: '1 jour' },
  ];

  useEffect(() => {
    const v = spec.crashLoopingFor;
    if (v && seuilOptions.some((o) => o.value === v)) setCrashThreshold(v);
  }, [spec.crashLoopingFor]);

  const patchCR = async (op: string, path: string, value: any) => {
    if (!cr) return;
    try {
      await k8sPatch({ model: CrashGuardModel, resource: cr, data: [{ op, path, value }] });
    } catch (e) {
      console.error('Erreur patch CrashGuard:', e);
    }
  };

  const handleForceScan = async () => {
    setIsScanning(true);
    await patchCR('replace', '/metadata/annotations', {
      ...(cr?.metadata?.annotations || {}),
      'ops.neutronit.io/force-scan': new Date().toISOString(),
    });
    setTimeout(() => setIsScanning(false), 1500);
  };

  const appliquerSeuil = async () => {
    if (crashThreshold === spec.crashLoopingFor) return;
    await patchCR('replace', '/spec/crashLoopingFor', crashThreshold);
    await handleForceScan();
  };

  // Seule action manuelle restante : remettre un workload en route.
  const demanderRestauration = (c: CrashTarget) => {
    if (!window.confirm(`Restaurer ${c.namespace}/${c.deployment} a ${c.replicasOrigine ?? '?'} replica(s) ?`)) return;
    const actions = spec.actionsDemandees || [];
    patchCR('add', '/spec/actionsDemandees', [...actions, {
      id: `${Date.now()}`,
      type: 'RESTORE',
      namespace: c.namespace,
      deployment: c.deployment,
      demandeeA: new Date().toISOString(),
    }]);
  };

  const restaurerTout = () => {
    if (dejaScales.length === 0) return;
    if (!window.confirm(`Restaurer les ${dejaScales.length} workload(s) scale(s) a 0 ?`)) return;
    const base = Date.now();
    patchCR('add', '/spec/actionsDemandees', [
      ...(spec.actionsDemandees || []),
      ...dejaScales.map((c, i) => ({
        id: `${base}-${i}`,
        type: 'RESTORE',
        namespace: c.namespace,
        deployment: c.deployment,
        demandeeA: new Date().toISOString(),
      })),
    ]);
  };

  const viderHistorique = () => {
    if (!window.confirm("Vider l'historique des actions ?")) return;
    patchCR('replace', '/status/historique', []);
  };

  // Prefixes proteges dans le code de l operateur : non retirables ici.
  const prefixesProteges = ['openshift-', 'kube-', 'redhat-', 'knative-'];
  const estProtege = (ns: string) =>
    prefixesProteges.some((pre) => ns.startsWith(pre)) ||
    ['default', 'openshift', 'crashguard-system'].includes(ns);

  const exclus = spec.excludedNamespaces || [];
  const tousNamespaces = (nsList || [])
    .map((n) => n.metadata?.name || '')
    .filter((n) => n && !estProtege(n) && !exclus.includes(n))
    .sort();

  const exclureNamespace = async (ns: string) => {
    if (!ns || exclus.includes(ns)) return;
    await patchCR('add', '/spec/excludedNamespaces', [...exclus, ns]);
    setNsAExclure('');
  };

  const reintegrerNamespace = async (ns: string) => {
    await patchCR('add', '/spec/excludedNamespaces', exclus.filter((x) => x !== ns));
  };

  // Pods en CrashLoopBackOff vus en direct, pas encore dans le dernier scan.
  const dejaConnus = new Set(toutesCibles.map((c) => `${c.namespace}/${c.deployment}`));
  const enDirect: CrashTarget[] = (podsCluster || [])
    .filter((pod: any) => {
      const ns = pod.metadata?.namespace || '';
      if (!ns || estProtege(ns) || exclus.includes(ns)) return false;
      const etats = pod.status?.containerStatuses || [];
      return etats.some((e: any) => (e.state?.waiting?.reason || '').includes('CrashLoopBackOff'));
    })
    .map((pod: any) => ({
      namespace: pod.metadata?.namespace || '',
      pod: pod.metadata?.name || '',
      deployment: pod.metadata?.labels?.app || pod.metadata?.name || '',
      agePod: '(direct)',
      restarts: (pod.status?.containerStatuses || [])
        .reduce((n: number, e: any) => n + (e.restartCount || 0), 0),
      sousSeuil: true,
      replicasActuels: 1,
    }))
    .filter((c: CrashTarget) => !dejaConnus.has(`${c.namespace}/${c.deployment}`));

  const enAttente = [...enAnomalie, ...enDirect];
  const nsAttente = Array.from(new Set(enAttente.map((c) => c.namespace))).sort();
  const visiblesAttente = nsFiltre === '__tous__'
    ? enAttente
    : enAttente.filter((c) => c.namespace === nsFiltre);

  const scaleActif = spec.scaleToZero ?? false;
  const couleurStatut = (s: string) => (s === 'OK' ? 'green' : s === 'IGNOREE' ? 'orange' : 'red');

  return (
    <>
      <DocumentTitle>{t('CrashGuard')}</DocumentTitle>
      <ListPageHeader title={t('CrashGuard — Surveillance Cluster')} />

      <PageSection>
        {!loaded && <p>{t('Chargement des données du cluster...')}</p>}
        {loadError && <p>{t('Erreur de lecture de la ressource CrashGuard.')}</p>}

        {loaded && !loadError && (
          <>
            <Card style={{ marginBottom: '1.5rem' }}>
              <CardTitle>{t('Contrôles et Paramètres du Scan')}</CardTitle>
              <CardBody>
                <Flex alignItems={{ default: 'alignItemsCenter' }} spaceItems={{ default: 'spaceItemsLg' }}>
                  <FlexItem>
                    <Button variant="primary" icon={<SyncAltIcon />} onClick={handleForceScan} isLoading={isScanning}>
                      {t('Forcer un scan maintenant')}
                    </Button>
                  </FlexItem>
                  <FlexItem style={{ display: 'flex', alignItems: 'center', gap: '0.5rem' }}>
                    <span>{t('Intervalle de scan :')}</span>
                    <FormSelect
                      value={spec.scanInterval || '5m'}
                      onChange={(_e, v) => patchCR('replace', '/spec/scanInterval', v)}
                      style={{ width: '160px' }}
                    >
                      {intervalOptions.map((o, i) => (
                        <FormSelectOption key={i} value={o.value} label={o.label} />
                      ))}
                    </FormSelect>
                  </FlexItem>
                  <FlexItem>
                    <Switch
                      id="scale-to-zero-switch"
                      label={scaleActif ? t('Scale à zéro automatique ACTIF') : t('Scale à zéro DÉSACTIVÉ')}
                      isChecked={scaleActif}
                      onChange={(_e, checked) => patchCR('replace', '/spec/scaleToZero', checked)}
                    />
                  </FlexItem>
                  <FlexItem style={{ display: 'flex', alignItems: 'center', gap: '0.5rem' }}>
                    <span>{t("Seuil d'âge du crash :")}</span>
                    <FormSelect value={crashThreshold} onChange={(_e, v) => setCrashThreshold(v)} style={{ width: '170px' }}>
                      {seuilOptions.map((o, i) => (
                        <FormSelectOption key={i} value={o.value} label={o.label} />
                      ))}
                    </FormSelect>
                    <Button variant="secondary" size="sm" icon={<FilterIcon />}
                      isDisabled={crashThreshold === spec.crashLoopingFor}
                      onClick={() => appliquerSeuil()}>
                      {t('Appliquer')}
                    </Button>
                    <span style={{ opacity: 0.7, fontSize: '0.85rem' }}>
                      {t('appliqué')} : <code>{spec.crashLoopingFor || '-'}</code>
                    </span>
                  </FlexItem>
                </Flex>
                <p style={{ marginTop: '0.75rem', opacity: 0.7, fontSize: '0.85rem' }}>
                  {t('Planification')} : <code>{status.cronSchedule || '-'}</code>
                  {status.dureeScan && <> · {t('durée')} : {status.dureeScan}</>}
                  {status.lastScanTime && <> · {t('dernier scan')} : {new Date(status.lastScanTime).toLocaleTimeString()}</>}
                </p>
                <p style={{ marginTop: '0.25rem', opacity: 0.6, fontSize: '0.85rem' }}>
                  {scaleActif
                    ? t('Tout workload en CrashLoopBackOff plus vieux que le seuil est scalé à 0 automatiquement.')
                    : t('Détection seule : aucun workload ne sera scalé.')}
                </p>
              </CardBody>
            </Card>

            <Gallery hasGutter style={{ marginBottom: '1.5rem' }}>
              <GalleryItem>
                <Card><CardBody>
                  <h3>{t('Pods scannés')}</h3>
                  <p style={{ fontSize: '1.8rem', fontWeight: 'bold' }}>{status.podsTotalCluster ?? 0}</p>
                </CardBody></Card>
              </GalleryItem>
              <GalleryItem>
                <Card><CardBody>
                  <h3>{t('CrashLoops détectés')}</h3>
                  <p style={{ fontSize: '1.8rem', fontWeight: 'bold', color: '#c9190b' }}>{status.podsDetectes ?? 0}</p>
                </CardBody></Card>
              </GalleryItem>
              <GalleryItem>
                <Card><CardBody>
                  <h3>{t('En attente de scale')}</h3>
                  <p style={{ fontSize: '1.8rem', fontWeight: 'bold' }}>{enAttente.length}</p>
                </CardBody></Card>
              </GalleryItem>
              <GalleryItem>
                <Card><CardBody>
                  <h3>{t('Scalés à 0')}</h3>
                  <p style={{ fontSize: '1.8rem', fontWeight: 'bold', color: '#f0ab00' }}>{dejaScales.length}</p>
                </CardBody></Card>
              </GalleryItem>
            </Gallery>

            <Card style={{ marginBottom: '1.5rem' }}>
              <CardBody>
                <Title headingLevel="h2" size="lg" style={{ marginBottom: '1rem' }}>
                  {t('Namespaces exclus du scan')}
                </Title>
                <Flex alignItems={{ default: 'alignItemsCenter' }} spaceItems={{ default: 'spaceItemsMd' }} style={{ marginBottom: '1rem' }}>
                  <FlexItem>
                    <FormSelect value={nsAExclure} onChange={(_e, v) => setNsAExclure(v)} style={{ width: '320px' }}>
                      <FormSelectOption value="" label={t('-- choisir un namespace --')} />
                      {tousNamespaces.map((ns, i) => (
                        <FormSelectOption key={i} value={ns} label={ns} />
                      ))}
                    </FormSelect>
                  </FlexItem>
                  <FlexItem>
                    <Button variant="secondary" size="sm" isDisabled={!nsAExclure} onClick={() => exclureNamespace(nsAExclure)}>
                      {t('Exclure ce namespace')}
                    </Button>
                  </FlexItem>
                  <FlexItem>
                    <span style={{ opacity: 0.7, fontSize: '0.85rem' }}>
                      {tousNamespaces.length} {t('namespaces disponibles')}
                    </span>
                  </FlexItem>
                </Flex>

                {exclus.length === 0 ? (
                  <p style={{ opacity: 0.7 }}>{t('Aucun namespace exclu manuellement.')}</p>
                ) : (
                  <Flex spaceItems={{ default: 'spaceItemsSm' }}>
                    {exclus.map((ns, i) => (
                      <FlexItem key={i}>
                        <Label color="orange" onClose={() => reintegrerNamespace(ns)}>{ns}</Label>
                      </FlexItem>
                    ))}
                  </Flex>
                )}

                <p style={{ marginTop: '1rem', opacity: 0.6, fontSize: '0.85rem' }}>
                  {t('Toujours protégés')} : <code>openshift-*</code>, <code>kube-*</code>, <code>redhat-*</code>, <code>knative-*</code>, <code>default</code>, <code>crashguard-system</code>
                </p>
              </CardBody>
            </Card>

            <Card style={{ marginBottom: '1.5rem' }}>
              <CardBody>
                <Flex alignItems={{ default: 'alignItemsCenter' }} spaceItems={{ default: 'spaceItemsMd' }} style={{ marginBottom: '1rem' }}>
                  <FlexItem>
                    <Title headingLevel="h2" size="lg">{t('Détectés, en attente de scale')}</Title>
                  </FlexItem>
                  <FlexItem style={{ display: 'flex', alignItems: 'center', gap: '0.5rem' }}>
                    <span>{t('Namespace :')}</span>
                    <FormSelect value={nsFiltre} onChange={(_e, v) => setNsFiltre(v)} style={{ width: '220px' }}>
                      <FormSelectOption value="__tous__" label={t('Tous les namespaces')} />
                      {nsAttente.map((ns, i) => <FormSelectOption key={i} value={ns} label={ns} />)}
                    </FormSelect>
                  </FlexItem>
                </Flex>

                <table className="pf-c-table pf-m-compact pf-m-grid-md" style={{ width: '100%' }}>
                  <thead>
                    <tr>
                      <th>{t('Pod')}</th>
                      <th>{t('Namespace')}</th>
                      <th>{t('Deployment')}</th>
                      <th>{t('Âge')}</th>
                      <th>{t('Restarts')}</th>
                      <th>{t('Replicas')}</th>
                      <th>{t('État')}</th>
                      <th>{t('Logs')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {visiblesAttente.length === 0 ? (
                      <tr><td colSpan={8} style={{ textAlign: 'center', padding: '1rem' }}>
                        {t('Aucun workload en attente.')}
                      </td></tr>
                    ) : (
                      visiblesAttente.map((c, i) => (
                        <tr key={i}>
                          <td><strong>{c.pod || '-'}</strong></td>
                          <td>{c.namespace}</td>
                          <td>{c.deployment}</td>
                          <td>{c.agePod || '-'}</td>
                          <td>{c.restarts ?? '-'}</td>
                          <td>{c.replicasActuels ?? '?'}</td>
                          <td>
                            {c.sousSeuil
                              ? <Label color="blue">{t('sous le seuil')}</Label>
                              : <Label color="red">{t('scale imminent')}</Label>}
                          </td>
                          <td>
                            {c.pod && (
                              <Button variant="link" size="sm" icon={<ExternalLinkAltIcon />} component="a"
                                href={`/k8s/ns/${c.namespace}/pods/${c.pod}/logs`} target="_blank">
                                {t('Logs')}
                              </Button>
                            )}
                          </td>
                        </tr>
                      ))
                    )}
                  </tbody>
                </table>
              </CardBody>
            </Card>

            <Card style={{ marginBottom: '1.5rem' }}>
              <CardBody>
                <Flex alignItems={{ default: 'alignItemsCenter' }} spaceItems={{ default: 'spaceItemsMd' }} style={{ marginBottom: '1rem' }}>
                  <FlexItem>
                    <Title headingLevel="h2" size="lg">{t('Workloads scalés à 0')}</Title>
                  </FlexItem>
                  <FlexItem>
                    <Button variant="secondary" size="sm" icon={<UndoIcon />}
                      isDisabled={dejaScales.length === 0} onClick={restaurerTout}>
                      {t('Tout restaurer')} ({dejaScales.length})
                    </Button>
                  </FlexItem>
                </Flex>
                <table className="pf-c-table pf-m-compact pf-m-grid-md" style={{ width: '100%' }}>
                  <thead>
                    <tr>
                      <th>{t('Deployment')}</th>
                      <th>{t('Namespace')}</th>
                      <th>{t("Replicas d'origine")}</th>
                      <th>{t('Actions')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {dejaScales.length === 0 ? (
                      <tr><td colSpan={4} style={{ textAlign: 'center', padding: '1rem' }}>
                        {t('Aucun workload scalé à 0.')}
                      </td></tr>
                    ) : (
                      dejaScales.map((c, i) => (
                        <tr key={i}>
                          <td><strong>{c.deployment}</strong></td>
                          <td>{c.namespace}</td>
                          <td>{c.replicasOrigine ?? '?'}</td>
                          <td>
                            <Button variant="secondary" size="sm" icon={<UndoIcon />}
                              onClick={() => demanderRestauration(c)}>
                              {t('Restaurer')}
                            </Button>
                          </td>
                        </tr>
                      ))
                    )}
                  </tbody>
                </table>
              </CardBody>
            </Card>

            {historique.length > 0 && (
              <Card>
                <CardBody>
                  <Flex alignItems={{ default: 'alignItemsCenter' }} spaceItems={{ default: 'spaceItemsMd' }} style={{ marginBottom: '1rem' }}>
                    <FlexItem>
                      <Title headingLevel="h2" size="lg">{t('Historique des actions')} ({t('24 h')})</Title>
                    </FlexItem>
                    <FlexItem>
                      <Button variant="link" size="sm" onClick={viderHistorique}>
                        {t('Vider')}
                      </Button>
                    </FlexItem>
                  </Flex>
                  <table className="pf-c-table pf-m-compact pf-m-grid-md" style={{ width: '100%' }}>
                    <thead>
                      <tr>
                        <th>{t('Date')}</th>
                        <th>{t('Type')}</th>
                        <th>{t('Cible')}</th>
                        <th>{t('Statut')}</th>
                        <th>{t('Résultat')}</th>
                      </tr>
                    </thead>
                    <tbody>
                      {historique.slice(0, 15).map((h, i) => (
                        <tr key={i}>
                          <td>{new Date(h.date).toLocaleString()}</td>
                          <td>{h.type === 'RESTORE' ? t('Restauration') : t('Scale à 0')}</td>
                          <td>{h.namespace}/{h.deployment}</td>
                          <td><Label color={couleurStatut(h.statut)}>{h.statut}</Label></td>
                          <td>{h.message || '-'}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </CardBody>
              </Card>
            )}
          </>
        )}
      </PageSection>
    </>
  );
};

export default CrashGuardPage;
