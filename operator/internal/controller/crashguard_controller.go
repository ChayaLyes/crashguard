package controller

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	opsv1alpha1 "github.com/ChayaLyes/crashguard-project/api/v1alpha1"
)

const (
	nsOperateur         = "crashguard-system"
	scheduleParDefaut   = "*/5 * * * *"
	labelManagedBy      = "app.kubernetes.io/managed-by"
	valeurManagedBy     = "crashguard"
	annOriginalReplicas = "crashguard.neutronit.io/original-replicas"
	annScaledAt         = "crashguard.neutronit.io/scaled-at"
	annIgnore           = "crashguard.neutronit.io/ignore"
	ttlJobSecondes      = 120
	ageMaxAction        = 10 * time.Minute
	ageMaxJobTermine    = 10 * time.Minute
	maxHistorique       = 20
	annForceScan        = "ops.neutronit.io/force-scan"
)

var prefixesProteges = []string{"openshift-", "kube-", "redhat-", "knative-"}
var nsProteges = []string{"default", "openshift", nsOperateur}

type CrashGuardReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=ops.neutronit.io,resources=crashguards,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=ops.neutronit.io,resources=crashguards/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=batch,resources=cronjobs,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch;delete

// Reconcile : l'operateur ne scanne JAMAIS les pods.
// Il fait 3 choses : piloter le CronJob, nettoyer les Jobs, executer les
// demandes venues des boutons du dashboard.
func (r *CrashGuardReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var cg opsv1alpha1.CrashGuard
	if err := r.Get(ctx, req.NamespacedName, &cg); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// --- 1. Le CronJob de scan ---
	schedule, nomCronJob, err := r.reconcilierCronJob(ctx, &cg)
	if err != nil {
		logger.Error(err, "reconciliation du CronJob")
		return ctrl.Result{}, err
	}

	// --- 1bis. Scan immediat demande depuis le dashboard ---
	if err := r.scanImmediat(ctx, &cg, nomCronJob); err != nil {
		logger.Error(err, "creation du job de scan manuel")
	}

	// --- 2. Menage des Jobs termines ---
	if n := r.nettoyerJobs(ctx); n > 0 {
		logger.Info("jobs termines supprimes", "nombre", n)
	}

	// --- 2bis. Remediation automatique ---
	// Le scanner a deja applique le seuil d age et les exclusions :
	// status.cibles ne contient QUE ce qui doit etre coupe.
	// L operateur revalide chaque cible puis scale, sans intervention.
	histAuto := r.remediationAuto(ctx, &cg)

	// --- 3. Execution des demandes du dashboard ---
	avantCoupes := append([]string(nil), cg.Spec.NamespacesCoupes...)
	historique, restantes := r.executerActions(ctx, &cg)
	historique = append(histAuto, historique...)
	historique = append(histAuto, historique...)

	// --- 4. On vide D ABORD la file d attente ---
	// Sinon l ecriture du status reveille l operateur, qui retrouve l action
	// encore dans la spec et la traite une seconde fois : d ou les doublons.
	// On garde la liste d exclusions telle que les actions namespace l ont
	// modifiee : sans ca, le namespace coupe redeviendrait visible au scan
	// suivant.
	coupes := cg.Spec.NamespacesCoupes
	if len(restantes) != len(cg.Spec.ActionsDemandees) || len(coupes) != len(avantCoupes) {
		avantSpec := cg.DeepCopy()
		avantSpec.Spec.NamespacesCoupes = avantCoupes
		cg.Spec.ActionsDemandees = restantes
		cg.Spec.NamespacesCoupes = coupes
		if err := r.Patch(ctx, &cg, client.MergeFrom(avantSpec)); err != nil {
			logger.Error(err, "retrait des actions traitees")
			return ctrl.Result{}, err
		}
	}

	// --- 5. Puis le status ---
	avant := cg.DeepCopy()
	cg.Status.CronJobName = nomCronJob
	cg.Status.CronSchedule = schedule
	if len(historique) > 0 {
		cg.Status.Historique = append(historique, cg.Status.Historique...)
		if len(cg.Status.Historique) > maxHistorique {
			cg.Status.Historique = cg.Status.Historique[:maxHistorique]
		}
	}
	// Purge : on ne garde que les 24 dernieres heures.
	if len(cg.Status.Historique) > 0 {
		limite := time.Now().Add(-24 * time.Hour)
		recent := cg.Status.Historique[:0]
		for _, h := range cg.Status.Historique {
			if h.Date.Time.After(limite) {
				recent = append(recent, h)
			}
		}
		cg.Status.Historique = recent
	}
	if err := r.Status().Patch(ctx, &cg, client.MergeFrom(avant)); err != nil {
		logger.Error(err, "ecriture du status")
	}

	// Reveil rare : le watch fait le vrai travail.
	return ctrl.Result{RequeueAfter: 1 * time.Minute}, nil
}

// reconcilierCronJob : CreateOrUpdate sur un nom FIXE. Jamais de doublon.
func (r *CrashGuardReconciler) reconcilierCronJob(ctx context.Context, cg *opsv1alpha1.CrashGuard) (string, string, error) {
	schedule := intervalleVersCron(cg.Spec.ScanInterval)
	nom := fmt.Sprintf("%s-scanner-cj", cg.Name)

	image := cg.Spec.ScannerImage
	if image == "" {
		image = os.Getenv("SCANNER_IMAGE")
	}
	if image == "" {
		return schedule, nom, fmt.Errorf("aucune image de scanner (spec.scannerImage ou SCANNER_IMAGE)")
	}

	cj := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: nom, Namespace: nsOperateur}}

	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, cj, func() error {
		if cj.Labels == nil {
			cj.Labels = map[string]string{}
		}
		cj.Labels[labelManagedBy] = valeurManagedBy

		cj.Spec.Schedule = schedule
		// Jamais deux scans en parallele.
		cj.Spec.ConcurrencyPolicy = batchv1.ForbidConcurrent
		// Pas de rattrapage en rafale apres une indisponibilite.
		cj.Spec.StartingDeadlineSeconds = ptr(int64(60))
		// Plafond dur : au maximum 2 Jobs conserves.
		cj.Spec.SuccessfulJobsHistoryLimit = ptr(int32(1))
		cj.Spec.FailedJobsHistoryLimit = ptr(int32(1))

		js := &cj.Spec.JobTemplate.Spec
		// Kubernetes supprime le Job ET son pod : c'est la protection
		// principale contre l'accumulation sur le disque.
		js.TTLSecondsAfterFinished = ptr(int32(ttlJobSecondes))
		js.BackoffLimit = ptr(int32(1))            // pas de boucle de recreation
		js.ActiveDeadlineSeconds = ptr(int64(300)) // un scan bloque est tue

		if cj.Spec.JobTemplate.Labels == nil {
			cj.Spec.JobTemplate.Labels = map[string]string{}
		}
		cj.Spec.JobTemplate.Labels[labelManagedBy] = valeurManagedBy
		if js.Template.Labels == nil {
			js.Template.Labels = map[string]string{}
		}
		js.Template.Labels[labelManagedBy] = valeurManagedBy

		js.Template.Spec.RestartPolicy = corev1.RestartPolicyNever
		js.Template.Spec.ServiceAccountName = "crashguard-scanner"
		js.Template.Spec.Containers = []corev1.Container{{
			Name:            "scanner",
			Image:           image,
			ImagePullPolicy: corev1.PullAlways,
			Args:            []string{"--scan-once"},
			Env: []corev1.EnvVar{
				{Name: "CRASHGUARD_NAME", Value: cg.Name},
				{Name: "POD_NAMESPACE", Value: nsOperateur},
			},
			Resources: cg.Spec.ScannerResources,
		}}
		// Le CronJob appartient au CR : supprimer le CR le supprime aussi.
		return controllerutil.SetControllerReference(cg, cj, r.Scheme)
	})

	return schedule, nom, err
}

// scanImmediat : declenche par l annotation posee par le bouton du dashboard.
// Nom de Job FIXE + suppression prealable : impossible d en accumuler,
// meme si l utilisateur clique dix fois de suite.
func (r *CrashGuardReconciler) scanImmediat(ctx context.Context, cg *opsv1alpha1.CrashGuard, nomCronJob string) error {
	demande := cg.Annotations[annForceScan]
	if demande == "" || demande == cg.Status.LastRemediationID {
		return nil // rien de nouveau
	}

	var cj batchv1.CronJob
	if err := r.Get(ctx, types.NamespacedName{Namespace: nsOperateur, Name: nomCronJob}, &cj); err != nil {
		return err
	}

	nomJob := cg.Name + "-scan-manuel"
	ancien := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: nomJob, Namespace: nsOperateur}}
	policy := metav1.DeletePropagationBackground
	_ = r.Delete(ctx, ancien, &client.DeleteOptions{PropagationPolicy: &policy})

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      nomJob,
			Namespace: nsOperateur,
			Labels:    map[string]string{labelManagedBy: valeurManagedBy},
		},
		Spec: cj.Spec.JobTemplate.Spec,
	}
	if err := r.Create(ctx, job); err != nil {
		return err
	}

	// On memorise la demande traitee : sans ca, un nouveau Job serait cree
	// a chaque reconciliation.
	avant := cg.DeepCopy()
	cg.Status.LastRemediationID = demande
	return r.Status().Patch(ctx, cg, client.MergeFrom(avant))
}

// remediationAuto : scale a 0 toutes les cibles remontees par le scanner.
// Chaque cible repasse par appliquerAction, donc par TOUTES les protections
// (interrupteur maitre, namespace protege, annotation ignore, deja a zero).
func (r *CrashGuardReconciler) remediationAuto(ctx context.Context, cg *opsv1alpha1.CrashGuard) []opsv1alpha1.EntreeHistorique {
	if !cg.Spec.ScaleToZero {
		return nil // interrupteur maitre sur OFF : on ne touche a rien
	}
	logger := log.FromContext(ctx)
	var hist []opsv1alpha1.EntreeHistorique
	n := int32(0)

	for _, c := range cg.Status.Cibles {
		if c.DejaScale || c.SousSeuil {
			continue // deja coupe, ou trop jeune pour le seuil
		}
		if n >= cg.Spec.MaxScalesParPassage {
			break // plafond anti-catastrophe
		}
		a := opsv1alpha1.ActionDemandee{
			ID:         "auto-" + c.Namespace + "-" + c.Deployment,
			Type:       "SCALE_TO_ZERO",
			Namespace:  c.Namespace,
			Deployment: c.Deployment,
			DemandeeA:  metav1.Now(),
		}
		statut, msg := r.appliquerAction(ctx, cg, a)
		if statut == "IGNOREE" {
			continue // deja a zero : inutile de tracer
		}
		hist = append(hist, entree(a, statut, "auto : "+msg))
		if statut == "OK" {
			n++
			logger.Info("scale automatique", "cible", c.Namespace+"/"+c.Deployment, "resultat", msg)
		}
	}
	return hist
}

// appliquerQuarantaine : dans un namespace coupe, scale a 0 tout Deployment
// qui a des replicas et dont un pod est en CrashLoopBackOff.
func (r *CrashGuardReconciler) appliquerQuarantaine(ctx context.Context, cg *opsv1alpha1.CrashGuard, ns string) int {
	if estProtege(ns) {
		return 0
	}
	var pods corev1.PodList
	if err := r.List(ctx, &pods, client.InNamespace(ns)); err != nil {
		return 0
	}

	enCrash := map[string]bool{}
	for i := range pods.Items {
		for _, cs := range pods.Items[i].Status.ContainerStatuses {
			if cs.State.Waiting != nil && strings.Contains(cs.State.Waiting.Reason, "CrashLoopBackOff") {
				enCrash[pods.Items[i].Labels["app"]] = true
			}
		}
	}
	if len(enCrash) == 0 {
		return 0
	}

	var deploys appsv1.DeploymentList
	if err := r.List(ctx, &deploys, client.InNamespace(ns)); err != nil {
		return 0
	}
	n := 0
	for i := range deploys.Items {
		d := &deploys.Items[i]
		if d.Annotations[annIgnore] == "true" {
			continue
		}
		if d.Spec.Replicas == nil || *d.Spec.Replicas == 0 {
			continue
		}
		if !enCrash[d.Name] {
			continue
		}
		avant := d.DeepCopy()
		if d.Annotations == nil {
			d.Annotations = map[string]string{}
		}
		d.Annotations[annOriginalReplicas] = strconv.Itoa(int(*d.Spec.Replicas))
		d.Annotations[annScaledAt] = time.Now().Format(time.RFC3339)
		d.Spec.Replicas = ptr(int32(0))
		if err := r.Patch(ctx, d, client.MergeFrom(avant)); err == nil {
			n++
		}
	}
	return n
}

// scalerNamespace : coupe tout le namespace et le marque comme exclu.
func (r *CrashGuardReconciler) scalerNamespace(ctx context.Context, cg *opsv1alpha1.CrashGuard, ns string) (string, string) {
	var deploys appsv1.DeploymentList
	if err := r.List(ctx, &deploys, client.InNamespace(ns)); err != nil {
		return "ECHEC", err.Error()
	}

	n := 0
	for i := range deploys.Items {
		d := &deploys.Items[i]
		if d.Annotations[annIgnore] == "true" {
			continue
		}
		if d.Spec.Replicas == nil || *d.Spec.Replicas == 0 {
			continue
		}
		avant := d.DeepCopy()
		if d.Annotations == nil {
			d.Annotations = map[string]string{}
		}
		d.Annotations[annOriginalReplicas] = strconv.Itoa(int(*d.Spec.Replicas))
		d.Annotations[annScaledAt] = time.Now().Format(time.RFC3339)
		d.Spec.Replicas = ptr(int32(0))
		if err := r.Patch(ctx, d, client.MergeFrom(avant)); err == nil {
			n++
		}
	}

	// Le namespace devient invisible pour le scanner.
	// Le namespace passe en quarantaine : il reste scanne, mais tout
	// workload qui y crashe sera scale automatiquement.
	if !slices.Contains(cg.Spec.NamespacesCoupes, ns) {
		cg.Spec.NamespacesCoupes = append(cg.Spec.NamespacesCoupes, ns)
	}
	return "OK", fmt.Sprintf("%d deployment(s) scale(s), namespace exclu", n)
}

// restaurerNamespace : remet les replicas d origine et rend le namespace visible.
func (r *CrashGuardReconciler) restaurerNamespace(ctx context.Context, cg *opsv1alpha1.CrashGuard, ns string) (string, string) {
	var deploys appsv1.DeploymentList
	if err := r.List(ctx, &deploys, client.InNamespace(ns)); err != nil {
		return "ECHEC", err.Error()
	}

	n := 0
	for i := range deploys.Items {
		d := &deploys.Items[i]
		orig, ok := d.Annotations[annOriginalReplicas]
		if !ok {
			continue
		}
		val, err := strconv.Atoi(orig)
		if err != nil || val <= 0 {
			continue
		}
		avant := d.DeepCopy()
		d.Spec.Replicas = ptr(int32(val))
		delete(d.Annotations, annOriginalReplicas)
		delete(d.Annotations, annScaledAt)
		if err := r.Patch(ctx, d, client.MergeFrom(avant)); err == nil {
			n++
		}
	}

	cg.Spec.NamespacesCoupes = slices.DeleteFunc(cg.Spec.NamespacesCoupes,
		func(x string) bool { return x == ns })
	return "OK", fmt.Sprintf("%d deployment(s) restaure(s), namespace reactive", n)
}

// nettoyerJobs : filtre TRIPLE (namespace + label + termine depuis 10 min).
// Aucun Job systeme ne peut etre touche.
func (r *CrashGuardReconciler) nettoyerJobs(ctx context.Context) int {
	var jobs batchv1.JobList
	if err := r.List(ctx, &jobs,
		client.InNamespace(nsOperateur),
		client.MatchingLabels{labelManagedBy: valeurManagedBy}); err != nil {
		return 0
	}

	n := 0
	for i := range jobs.Items {
		j := &jobs.Items[i]
		if j.Status.CompletionTime == nil && j.Status.Failed == 0 {
			continue // encore en cours
		}
		fin := time.Now()
		if j.Status.CompletionTime != nil {
			fin = j.Status.CompletionTime.Time
		}
		if time.Since(fin) < ageMaxJobTermine && j.Status.Failed == 0 {
			continue
		}
		// Background : supprime le Job ET ses pods (sinon le pod survit).
		policy := metav1.DeletePropagationBackground
		if err := r.Delete(ctx, j, &client.DeleteOptions{PropagationPolicy: &policy}); err == nil {
			n++
		}
	}
	return n
}

// executerActions : traite la file remplie par les boutons du dashboard.
// AUCUNE action n'est declenchee automatiquement.
func (r *CrashGuardReconciler) executerActions(ctx context.Context, cg *opsv1alpha1.CrashGuard) ([]opsv1alpha1.EntreeHistorique, []opsv1alpha1.ActionDemandee) {
	logger := log.FromContext(ctx)
	var hist []opsv1alpha1.EntreeHistorique
	restantes := []opsv1alpha1.ActionDemandee{}

	traitees := 0
	for _, a := range cg.Spec.ActionsDemandees {
		// Une demande trop vieille est jetee sans etre executee.
		if time.Since(a.DemandeeA.Time) > ageMaxAction {
			hist = append(hist, entree(a, "IGNOREE", "demande expiree"))
			continue
		}
		if int32(traitees) >= cg.Spec.MaxScalesParPassage {
			restantes = append(restantes, a) // on reprendra au prochain tour
			continue
		}

		statut, msg := r.appliquerAction(ctx, cg, a)
		hist = append(hist, entree(a, statut, msg))
		traitees++
		logger.Info("action traitee", "type", a.Type, "cible", a.Namespace+"/"+a.Deployment, "statut", statut)
	}
	return hist, restantes
}

// appliquerAction : l'operateur ne fait confiance a RIEN. Il revalide tout.
func (r *CrashGuardReconciler) appliquerAction(ctx context.Context, cg *opsv1alpha1.CrashGuard, a opsv1alpha1.ActionDemandee) (string, string) {
	if !cg.Spec.ScaleToZero {
		return "REFUSEE", "interrupteur maitre scaleToZero desactive"
	}
	if estProtege(a.Namespace) {
		return "REFUSEE", "namespace protege"
	}

	// Les actions namespace passent AVANT la recherche du Deployment :
	// elles ne ciblent aucun deployment en particulier, donc le Get
	// echouerait sur un nom vide.
	switch a.Type {
	case "SCALE_NAMESPACE":
		return r.scalerNamespace(ctx, cg, a.Namespace)
	case "RESTORE_NAMESPACE":
		return r.restaurerNamespace(ctx, cg, a.Namespace)
	}

	var d appsv1.Deployment
	if err := r.Get(ctx, types.NamespacedName{Namespace: a.Namespace, Name: a.Deployment}, &d); err != nil {
		return "ECHEC", "deployment introuvable"
	}
	if d.Annotations[annIgnore] == "true" {
		return "REFUSEE", "deployment marque ignore"
	}

	avant := d.DeepCopy()
	if d.Annotations == nil {
		d.Annotations = map[string]string{}
	}

	switch a.Type {
	case "SCALE_TO_ZERO":
		actuel := int32(1)
		if d.Spec.Replicas != nil {
			actuel = *d.Spec.Replicas
		}
		if actuel == 0 {
			return "IGNOREE", "deja a zero"
		}
		// On memorise AVANT de scaler : sans ca, pas de retour arriere.
		d.Annotations[annOriginalReplicas] = strconv.Itoa(int(actuel))
		d.Annotations[annScaledAt] = time.Now().Format(time.RFC3339)
		d.Spec.Replicas = ptr(int32(0))
		if err := r.Patch(ctx, &d, client.MergeFrom(avant)); err != nil {
			return "ECHEC", err.Error()
		}
		return "OK", fmt.Sprintf("%d -> 0", actuel)

	case "RESTORE":
		orig, ok := d.Annotations[annOriginalReplicas]
		if !ok {
			return "ECHEC", "aucune valeur d origine memorisee"
		}
		n, err := strconv.Atoi(orig)
		if err != nil || n <= 0 {
			return "ECHEC", "valeur d origine invalide"
		}
		d.Spec.Replicas = ptr(int32(n))
		delete(d.Annotations, annOriginalReplicas)
		delete(d.Annotations, annScaledAt)
		if err := r.Patch(ctx, &d, client.MergeFrom(avant)); err != nil {
			return "ECHEC", err.Error()
		}
		return "OK", fmt.Sprintf("0 -> %d", n)
	}
	return "ECHEC", "type d action inconnu"
}

func entree(a opsv1alpha1.ActionDemandee, statut, msg string) opsv1alpha1.EntreeHistorique {
	return opsv1alpha1.EntreeHistorique{
		ActionID:   a.ID,
		Type:       a.Type,
		Namespace:  a.Namespace,
		Deployment: a.Deployment,
		Date:       metav1.Now(),
		Statut:     statut,
		Message:    msg,
	}
}

func estProtege(ns string) bool {
	for _, p := range prefixesProteges {
		if strings.HasPrefix(ns, p) {
			return true
		}
	}
	for _, e := range nsProteges {
		if ns == e {
			return true
		}
	}
	return false
}

// intervalleVersCron : seules les valeurs du menu du dashboard tombent juste.
func intervalleVersCron(interval string) string {
	d, err := time.ParseDuration(interval)
	if err != nil || d < time.Minute {
		return scheduleParDefaut
	}
	m := int(d.Minutes())
	if m < 60 {
		if 60%m != 0 {
			return scheduleParDefaut // ex 7m : sauterait a la fin de l heure
		}
		return fmt.Sprintf("*/%d * * * *", m)
	}
	h := int(d.Hours())
	if h < 24 {
		if 24%h != 0 {
			return scheduleParDefaut
		}
		return fmt.Sprintf("0 */%d * * *", h)
	}
	return "0 0 * * *"
}

func ptr[T any](v T) *T { return &v }

func (r *CrashGuardReconciler) SetupWithManager(mgr ctrl.Manager) error {
	// Aucun Watch sur les pods : c'est ce qui rend l'operateur leger.
	return ctrl.NewControllerManagedBy(mgr).
		For(&opsv1alpha1.CrashGuard{}).
		Owns(&batchv1.CronJob{}).
		Complete(r)
}
