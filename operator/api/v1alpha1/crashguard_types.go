package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ActionDemandee représente une demande explicite d'action depuis le dashboard
type ActionDemandee struct {
	ID         string      `json:"id"`
	Type       string      `json:"type"` // "SCALE_TO_ZERO" ou "RESTORE"
	Namespace  string      `json:"namespace"`
	Deployment string      `json:"deployment"`
	DemandeeA  metav1.Time `json:"demandeeA"`
}

// ScaleTarget représente un pod / workload détecté par le scanner
type ScaleTarget struct {
	Pod             string      `json:"pod"`
	Namespace       string      `json:"namespace"`
	Deployment      string      `json:"deployment"`
	Restarts        int32       `json:"restarts"`
	AgePod          string      `json:"agePod,omitempty"`
	CrashLoopingFor string      `json:"crashLoopingFor,omitempty"`
	SousSeuil       bool        `json:"sousSeuil,omitempty"`
	DejaScale       bool        `json:"dejaScale,omitempty"`
	ReplicasActuels int32       `json:"replicasActuels,omitempty"`
	ReplicasOrigine int32       `json:"replicasOrigine,omitempty"`
	DernierCrash    metav1.Time `json:"dernierCrash,omitempty"`
}

// EntreeHistorique enregistre chaque action de remédiation
type EntreeHistorique struct {
	ActionID   string      `json:"actionID"`
	Type       string      `json:"type"`
	Namespace  string      `json:"namespace"`
	Deployment string      `json:"deployment"`
	Date       metav1.Time `json:"date"`
	Statut     string      `json:"statut"`
	Message    string      `json:"message,omitempty"`
}

type CrashGuardSpec struct {
	// ScannerImage : image lancee par le CronJob de scan.
	// +optional
	ScannerImage string `json:"scannerImage,omitempty"`

	// ScannerResources : limites CPU/memoire du pod de scan.
	// +optional
	ScannerResources corev1.ResourceRequirements `json:"scannerResources,omitempty"`

	// ScanInterval : temps entre deux scans ("1m", "5m", "15m", "1h").
	// +kubebuilder:default="5m"
	ScanInterval string `json:"scanInterval,omitempty"`

	// CrashLoopingFor : age minimum d'un pod en crash pour apparaitre.
	// +kubebuilder:default="10m"
	CrashLoopingFor string `json:"crashLoopingFor,omitempty"`

	// ScaleToZero : INTERRUPTEUR MAITRE.
	// +kubebuilder:default=false
	ScaleToZero bool `json:"scaleToZero,omitempty"`

	// MaxScalesParPassage : limite anti-catastrophe de remediations par cycle.
	// +kubebuilder:default=3
	MaxScalesParPassage int32 `json:"maxScalesParPassage,omitempty"`

	// ActionsDemandees : file d'attente alimentee par les boutons du dashboard.
	// +optional
	ActionsDemandees []ActionDemandee `json:"actionsDemandees,omitempty"`

	// IncludedNamespaces : liste blanche de namespaces.
	// +optional
	IncludedNamespaces []string `json:"includedNamespaces,omitempty"`

	// NamespacesCoupes : namespaces mis en quarantaine par un clic.
	// Ils restent scannes, et tout workload qui y crashe est scale a 0
	// automatiquement, sans passer par le tableau des anomalies.
	// +optional
	NamespacesCoupes []string `json:"namespacesCoupes,omitempty"`

	// ExcludedNamespaces : liste noire de namespaces.
	// +optional
	ExcludedNamespaces []string `json:"excludedNamespaces,omitempty"`
}

type CrashGuardStatus struct {
	// CronJobName : nom du CronJob pilote par l operateur.
	CronJobName string `json:"cronJobName,omitempty"`

	// CronSchedule : preuve de la configuration reelle du CronJob.
	CronSchedule string `json:"cronSchedule,omitempty"`

	// ScanID : identifiant unique du dernier scan execute.
	ScanID string `json:"scanID,omitempty"`

	// LastRemediationID : identifiant evitant les doubles remediations.
	LastRemediationID string `json:"lastRemediationID,omitempty"`

	// Cibles : liste des pods/workloads detectes par le scanner.
	// +optional
	Cibles []ScaleTarget `json:"cibles,omitempty"`

	// PodsTotalCluster : total des pods inspectes sur le cluster
	PodsTotalCluster int32 `json:"podsTotalCluster,omitempty"`

	// PodsDetectes : nombre de pods detectes en CrashLoop
	PodsDetectes int32 `json:"podsDetectes,omitempty"`

	// PodsRetenus : nombre de cibles retenues apres filtres
	PodsRetenus int32 `json:"podsRetenus,omitempty"`

	// DureeScan : temps mis par le scanner (ex: "1.2s")
	DureeScan string `json:"dureeScan,omitempty"`

	// LastScanTime : horodatage du dernier passage
	// +optional
	LastScanTime *metav1.Time `json:"lastScanTime,omitempty"`

	// Historique : audit des 20 dernieres remediations.
	// +optional
	Historique []EntreeHistorique `json:"historique,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=cg
type CrashGuard struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   CrashGuardSpec   `json:"spec,omitempty"`
	Status CrashGuardStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type CrashGuardList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []CrashGuard `json:"items"`
}

func init() {
	SchemeBuilder.Register(&CrashGuard{}, &CrashGuardList{})
}
