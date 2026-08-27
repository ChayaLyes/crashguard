# CrashGuard

Opérateur Kubernetes qui détecte les workloads en `CrashLoopBackOff` sur un
cluster OpenShift et les scale automatiquement à zéro, avec un dashboard
intégré à la console.

---

## Le problème

Un pod en `CrashLoopBackOff` redémarre indéfiniment — toutes les 5 minutes une
fois le backoff au plafond. Chaque redémarrage consomme du CPU, écrit des logs
et remplit le disque du nœud.

Sur un cluster à 165 pods, un workload à **1428 redémarrages** peut passer
inaperçu pendant des jours. Sur un SNO, l'accumulation finit par provoquer un
`DiskPressure` et l'éviction massive de pods.

Le problème n'est pas de détecter un crash — la console le montre. C'est que
personne ne remarque celui qui redémarre depuis cinq jours.

---

## Architecture

```
   Dashboard (plugin console OpenShift)
        |  écrit la config (spec)      ^  lit les résultats (status)
        v                              |
   +------------- CRD CrashGuard --------------+
   | spec   : scanInterval, scaleToZero,       |
   |          crashLoopingFor, exclusions      |
   | status : cibles, historique               |
   +-------------------------------------------+
        ^ écrit status.cibles          |  lit les cibles
        |                              v
   CronJob (scanner)              Opérateur
   = LES YEUX                     = LES MAINS
   - LIST paginé, sans cache      - ne liste jamais les pods
   - ServiceAccount lecture seule - revérifie chaque cible
   - pod éphémère (~60 ms)        - scale les Deployments
                                  - réconcilie le CronJob
```

**Séparation des privilèges** : le scanner voit tout le cluster mais ne peut
rien écrire ; l'opérateur peut écrire mais ne liste jamais les pods. Deux
ServiceAccounts, deux rayons d'explosion différents.

**Pourquoi un CronJob et pas une boucle** : un opérateur qui scanne en continu
maintient un watch permanent sur tous les pods et garde des milliers d'objets
en mémoire. Le scanner, lui, est un pod éphémère avec un client direct sans
cache : il liste, calcule, écrit, et meurt. Entre deux scans, rien ne tourne.

---

## Fonctionnalités

- Détection de tous les pods en `CrashLoopBackOff` du cluster
- Seuil d'âge configurable : sous le seuil, détection seule ; au-dessus, scale
- Scale à zéro automatique, avec mémorisation des replicas d'origine
- Restauration unitaire ou groupée depuis le dashboard
- Exclusion de namespaces, avec la liste complète du cluster
- Namespaces système protégés en dur (`openshift-`, `kube-`, `redhat-`, `knative-`)
- Interrupteur maître pour un mode observation
- Historique des actions sur 24 h
- Intervalle de scan reconfigurable depuis l'interface

---

## Structure du dépôt

```
operator/                    opérateur Go (kubebuilder)
├── api/v1alpha1/            définition de la CRD
├── internal/scanner/        le scan (mode --scan-once)
├── internal/controller/     réconciliation et remédiation
├── config/                  manifests CRD, RBAC, déploiement
└── Dockerfile

crashguard-plugin-421/       plugin console (React + PatternFly)
├── console-extensions.json  déclaration de la page dans le menu
├── nginx.conf               HTTPS 9443 + certificats du cluster
├── Dockerfile.fast          image à partir du dist local
└── src/components/
    └── CrashGuardPage.tsx   le dashboard

docs/                        guide de test et documentation
```

---

## Installation

### Prérequis

- OpenShift 4.10 ou supérieur
- Go 1.21+, Node 18+, podman ou docker
- Droits cluster-admin

### 1. L'opérateur

```bash
cd operator
make manifests generate
make install                     # installe la CRD sur le cluster

GOOS=linux GOARCH=amd64 go build -o bin/manager-linux cmd/main.go
podman build --platform linux/amd64 -t <registry>/crashguard-operator:v1 .
podman push <registry>/crashguard-operator:v1

make deploy IMG=<registry>/crashguard-operator:v1
oc set env deployment/crashguard-controller-manager \
  SCANNER_IMAGE=<registry>/crashguard-operator:v1 -n crashguard-system
```

Le `--platform linux/amd64` est indispensable si vous développez sur un Mac ARM.

**Attention** : le Dockerfile copie `bin/manager-linux`, il ne compile pas le Go.
Toujours recompiler le binaire avant de construire l'image.

### 2. Le plugin console

```bash
cd crashguard-plugin-421
npm install
npm run build

podman build --platform linux/amd64 -f Dockerfile.fast \
  -t <registry>/crashguard-plugin:v1 .
podman push <registry>/crashguard-plugin:v1

oc apply -f manifests/
oc patch console.operator cluster --type=json \
  -p '[{"op":"add","path":"/spec/plugins/-","value":"crashguard-plugin"}]'
```

Le dashboard apparaît dans **Observe → CrashGuard**.

### 3. Créer le CR

```bash
oc apply -f operator/config/samples/ops_v1alpha1_crashguard.yaml
```

---

## Configuration

Tout se règle depuis le dashboard, ou directement dans le CR :

```yaml
apiVersion: ops.neutronit.io/v1alpha1
kind: CrashGuard
metadata:
  name: crashguard-sample
spec:
  scaleToZero: false          # interrupteur maître
  crashLoopingFor: "2h"       # seuil d'âge avant scale
  scanInterval: "5m"          # pilote le schedule du CronJob
  maxScalesParPassage: 3      # plafond anti-catastrophe
  excludedNamespaces: []      # namespaces ignorés
  scannerImage: <registry>/crashguard-operator:v1
```

| Champ | Effet |
|---|---|
| `scaleToZero` | `false` = observation seule, aucune écriture sur le cluster |
| `crashLoopingFor` | `0s` = aucun filtre, scale dès détection ; `2h` = attendre 2 h |
| `scanInterval` | traduit en expression cron par l'opérateur (`5m` → `*/5 * * * *`) |
| `excludedNamespaces` | ignorés par le scanner, jamais scalés |
| `maxScalesParPassage` | nombre maximum de scales par cycle de réconciliation |

### Exclure un workload individuellement

Le propriétaire d'une application peut la protéger lui-même :

```bash
oc annotate deployment mon-app crashguard.neutronit.io/ignore=true
```

---

## Garde-fous

| Protection | Mécanisme |
|---|---|
| Interrupteur maître | `scaleToZero: false` bloque toute écriture |
| Namespaces système | préfixes protégés en dur, non désactivables |
| Exclusion par équipe | annotation `crashguard.neutronit.io/ignore` |
| Retour arrière | replicas d'origine mémorisés avant tout scale |
| Anti-catastrophe | plafond de scales par cycle |
| Anti-accumulation | `ttlSecondsAfterFinished: 120`, `historyLimit: 1` |
| Anti-concurrence | `concurrencyPolicy: Forbid`, `backoffLimit: 1` |
| Nettoyage sûr | triple filtre : namespace + label + OwnerReference |
| Périmètre RBAC | aucun droit `delete` sur les CronJobs |

---

## Coût pour le cluster

| Composant | Empreinte |
|---|---|
| Opérateur | 1 pod, ~13 MiB, CPU quasi nul |
| Scanner | pod éphémère, ~60 ms par scan, s'auto-détruit après 120 s |
| Plugin | 1 pod nginx |

Un scan complet de 165 pods prend moins de 100 millisecondes.

---

## Tests

Voir `docs/GUIDE-TEST-CRASHGUARD.md` — 10 scénarios couvrant :

1. Un workload sain n'est jamais touché
2. Détection sans action sous le seuil
3. Scale automatique au dépassement du seuil
4. Effet immédiat du changement de seuil
5. Namespace exclu : jamais scalé, même en crash permanent
6. Restauration unitaire et groupée
7. Mode observation (interrupteur maître)
8. Intervalle de scan reconfigurable
9. Namespaces système intouchables
10. Charge réelle sur le cluster

---

## Dépannage

| Symptôme | Cause probable | Correction |
|---|---|---|
| Plugin « Degraded » | nginx en HTTP | vérifier que `nginx.conf` est dans l'image (HTTPS 9443) |
| Dashboard vide | CRD cluster-scoped | retirer `namespace:` du watch dans le plugin |
| Ancien code déployé | binaire non recompilé | `strings bin/manager-linux \| grep <nouveau texte>` |
| Ancienne page affichée | cache navigateur | `Cmd+Maj+R`, puis `oc rollout restart deployment/console -n openshift-console` |
| Le CronJob lance la mauvaise image | `spec.scannerImage` figé | patcher le CR avec la bonne image |

---

## Limites connues

- Seuls les `Deployment` sont gérés (pas les `StatefulSet` ni les `DaemonSet`)
- Délai de détection : au plus un intervalle de scan
- Pas encore d'Events Kubernetes ni de métriques Prometheus

## Évolutions envisagées

- Events Kubernetes sur les Deployments ciblés, pour remonter dans `oc describe`
- Métriques Prometheus (`crashguard_pods_detectes`, `crashguard_scan_duration_seconds`)
- Support des StatefulSets via le subresource `scale`
- Vérification des permissions (`SelfSubjectAccessReview`) avant d'afficher les actions

---

## Auteur

Développé au cours d'un stage de fin d'études chez Neutron IT.
