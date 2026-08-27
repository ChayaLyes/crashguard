package scanner

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	opsv1alpha1 "github.com/ChayaLyes/crashguard-project/api/v1alpha1"
)

const (
	AnnotationOriginalReplicas = "crashguard.neutronit.io/original-replicas"
	AnnotationIgnore           = "crashguard.neutronit.io/ignore"
	LabelManagedBy             = "app.kubernetes.io/managed-by"
	taillePage                 = 500
)

var protectedPrefixes = []string{"openshift-", "kube-", "redhat-", "knative-"}
var protectedExact = []string{"default", "openshift"}

// Run : execute UN scan puis rend la main. Aucune boucle, aucun watch.
// Ce code ne modifie JAMAIS un Deployment : il detecte, il ecrit le status.
func Run(ctx context.Context) error {
	logger := log.FromContext(ctx)
	debut := time.Now()

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(opsv1alpha1.AddToScheme(scheme))

	cfg, err := ctrl.GetConfig()
	if err != nil {
		return fmt.Errorf("kubeconfig introuvable: %w", err)
	}

	// client.New = client DIRECT, sans cache et sans informer.
	// C'est ce qui rend le scan leger : rien n'est garde en memoire.
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("creation du client: %w", err)
	}

	nomCR := envOu("CRASHGUARD_NAME", "crashguard-sample")
	monNamespace := envOu("POD_NAMESPACE", "crashguard-system")

	var cg opsv1alpha1.CrashGuard
	if err := c.Get(ctx, types.NamespacedName{Name: nomCR}, &cg); err != nil {
		return fmt.Errorf("lecture du CrashGuard %q: %w", nomCR, err)
	}

	seuil := time.Duration(0)
	if cg.Spec.CrashLoopingFor != "" {
		if d, err := time.ParseDuration(cg.Spec.CrashLoopingFor); err == nil {
			seuil = d
		} else {
			logger.Info("crashLoopingFor invalide, seuil ignore", "valeur", cg.Spec.CrashLoopingFor)
		}
	}

	exclus := map[string]bool{}
	for _, ns := range cg.Spec.ExcludedNamespaces {
		exclus[ns] = true
	}
	// Namespaces en quarantaine : leurs workloads ne sont pas des
	// anomalies a arbitrer, l operateur les coupe automatiquement.
	coupes := map[string]bool{}
	for _, ns := range cg.Spec.NamespacesCoupes {
		coupes[ns] = true
	}

	inclus := map[string]bool{}
	for _, ns := range cg.Spec.IncludedNamespaces {
		inclus[ns] = true
	}

	now := time.Now()
	total := 0
	detectes := 0
	cibles := []opsv1alpha1.ScaleTarget{}
	dejaVus := map[string]bool{}

	// --- Passe 1 : les pods en CrashLoopBackOff, page par page ---
	opts := []client.ListOption{client.Limit(taillePage)}
	for {
		var pods corev1.PodList
		if err := c.List(ctx, &pods, opts...); err != nil {
			return fmt.Errorf("list des pods: %w", err)
		}
		total += len(pods.Items)

		for i := range pods.Items {
			pod := &pods.Items[i]
			ns := pod.Namespace

			if ns == monNamespace {
				continue // CrashGuard ne se surveille pas lui-meme
			}
			if pod.Labels[LabelManagedBy] == "crashguard" {
				continue
			}
			if _, olm := pod.Labels["olm.owner"]; olm {
				continue // gere par l'OperatorHub, le scaler serait inutile
			}
			if isProtected(ns) || exclus[ns] {
				continue
			}
			if len(inclus) > 0 && !inclus[ns] {
				continue // mode liste blanche
			}
			if !isCrashLooping(pod) {
				continue
			}
			detectes++

			age := podAge(pod, now)
			// Trop jeune : on la remonte quand meme pour l affichage,
			// marquee SousSeuil. L operateur ne la scalera pas.
			sousSeuil := age < seuil

			if coupes[ns] {
				continue // quarantaine : traite par l operateur, pas affiche ici
			}

			deploy, err := resolveDeployment(ctx, c, pod)
			if err != nil || deploy == nil {
				continue // pod de Job, DaemonSet, StatefulSet : hors perimetre
			}
			if deploy.Annotations[AnnotationIgnore] == "true" {
				continue // le proprietaire de l'app s'est protege lui-meme
			}
			// Deja scale par CrashGuard : il appartient a la liste des workloads
			// coupes, plus aux anomalies. Sans ce test il reviendrait dans le
			// tableau des qu un pod y recrashe.
			if _, deja := deploy.Annotations[AnnotationOriginalReplicas]; deja {
				continue
			}

			cle := deploy.Namespace + "/" + deploy.Name
			if dejaVus[cle] {
				continue
			}
			dejaVus[cle] = true

			var replicas int32 = 1
			if deploy.Spec.Replicas != nil {
				replicas = *deploy.Spec.Replicas
			}

			cibles = append(cibles, opsv1alpha1.ScaleTarget{
				Namespace:       deploy.Namespace,
				Deployment:      deploy.Name,
				Pod:             pod.Name,
				ReplicasActuels: replicas,
				AgePod:          age.Round(time.Second).String(),
				Restarts:        nbRestarts(pod),
				SousSeuil:       sousSeuil,
			})
		}

		if pods.Continue == "" {
			break
		}
		opts = []client.ListOption{client.Limit(taillePage), client.Continue(pods.Continue)}
	}

	// --- Passe 2 : les Deployments deja scales a 0 par CrashGuard ---
	// Sans cette passe ils seraient invisibles (plus aucun pod),
	// et le bouton Restaurer n'aurait rien a afficher.
	var deploys appsv1.DeploymentList
	if err := c.List(ctx, &deploys); err != nil {
		logger.Info("list des deployments impossible, passe 2 ignoree", "err", err.Error())
	} else {
		for i := range deploys.Items {
			d := &deploys.Items[i]
			orig, ok := d.Annotations[AnnotationOriginalReplicas]
			if !ok {
				continue
			}
			if d.Spec.Replicas == nil || *d.Spec.Replicas != 0 {
				continue
			}
			n, _ := strconv.Atoi(orig)
			cibles = append(cibles, opsv1alpha1.ScaleTarget{
				Namespace:       d.Namespace,
				Deployment:      d.Name,
				ReplicasActuels: 0,
				AgePod:          "-",
				DejaScale:       true,
				ReplicasOrigine: int32(n),
			})
		}
	}

	// --- Ecriture du status (patch partiel : on ne touche pas aux
	// champs ecrits par l'operateur) ---
	avant := cg.DeepCopy()
	maintenant := metav1.Now()
	cg.Status.ScanID = maintenant.Format(time.RFC3339Nano)
	cg.Status.LastScanTime = &maintenant
	cg.Status.PodsTotalCluster = int32(total)
	cg.Status.PodsDetectes = int32(detectes)
	// Ne compte que les vraies anomalies : les workloads deja scales
	// vivent dans leur propre liste, pas dans ce compteur.
	retenus := 0
	for _, c := range cibles {
		if !c.DejaScale && !c.SousSeuil {
			retenus++
		}
	}
	cg.Status.PodsRetenus = int32(retenus)
	cg.Status.Cibles = cibles
	cg.Status.DureeScan = time.Since(debut).Round(time.Millisecond).String()

	if err := c.Status().Patch(ctx, &cg, client.MergeFrom(avant)); err != nil {
		return fmt.Errorf("ecriture du status: %w", err)
	}

	logger.Info("scan termine",
		"pods_total", total,
		"crashloop_detectes", detectes,
		"cibles", len(cibles),
		"duree", cg.Status.DureeScan)
	return nil
}

func resolveDeployment(ctx context.Context, c client.Client, pod *corev1.Pod) (*appsv1.Deployment, error) {
	for _, ref := range pod.OwnerReferences {
		if ref.Controller == nil || !*ref.Controller || ref.Kind != "ReplicaSet" {
			continue
		}
		var rs appsv1.ReplicaSet
		if err := c.Get(ctx, types.NamespacedName{Namespace: pod.Namespace, Name: ref.Name}, &rs); err != nil {
			return nil, err
		}
		for _, rsRef := range rs.OwnerReferences {
			if rsRef.Kind != "Deployment" {
				continue
			}
			var d appsv1.Deployment
			if err := c.Get(ctx, types.NamespacedName{Namespace: pod.Namespace, Name: rsRef.Name}, &d); err != nil {
				return nil, err
			}
			return &d, nil
		}
	}
	return nil, nil
}

func podAge(pod *corev1.Pod, now time.Time) time.Duration {
	if pod.Status.StartTime != nil {
		return now.Sub(pod.Status.StartTime.Time)
	}
	return now.Sub(pod.CreationTimestamp.Time)
}

func nbRestarts(pod *corev1.Pod) int32 {
	var n int32
	for _, cs := range pod.Status.ContainerStatuses {
		n += cs.RestartCount
	}
	return n
}

func isProtected(ns string) bool {
	for _, p := range protectedPrefixes {
		if strings.HasPrefix(ns, p) {
			return true
		}
	}
	for _, e := range protectedExact {
		if ns == e {
			return true
		}
	}
	return false
}

func isCrashLooping(pod *corev1.Pod) bool {
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.State.Waiting != nil && strings.Contains(cs.State.Waiting.Reason, "CrashLoopBackOff") {
			return true
		}
	}
	return false
}

func envOu(cle, defaut string) string {
	if v := os.Getenv(cle); v != "" {
		return v
	}
	return defaut
}
