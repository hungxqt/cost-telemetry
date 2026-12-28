package transform

import (
	"sort"
	"strings"
)

// FOCUS 1.0 ServiceCategory values used by the mappings below.
const (
	catAI         = "AI and Machine Learning"
	catAnalytics  = "Analytics"
	catBusiness   = "Business Applications"
	catCompute    = "Compute"
	catDatabases  = "Databases"
	catDeveloper  = "Developer Tools"
	catIdentity   = "Identity"
	catIntegrate  = "Integration"
	catManagement = "Management and Governance"
	catNetworking = "Networking"
	catSecurity   = "Security"
	catStorage    = "Storage"
	catWeb        = "Web"
)

// awsServiceCategory classifies CUR 2.0 product codes. CUR 2.0 has no
// ServiceCategory column; the classification follows the FOCUS categories
// for the common services. A product code that is not listed stays
// unclassified (NULL) instead of being guessed.
var awsServiceCategory = map[string]string{
	"AmazonEC2": catCompute, "AWSLambda": catCompute, "AmazonECS": catCompute, "AmazonEKS": catCompute,
	"AWSBatch": catCompute, "AmazonLightsail": catCompute, "AmazonECR": catCompute,
	"AmazonS3": catStorage, "AmazonEFS": catStorage, "AmazonFSx": catStorage, "AWSBackup": catStorage,
	"AmazonGlacier": catStorage, "AWSStorageGateway": catStorage,
	"AmazonRDS": catDatabases, "AmazonDynamoDB": catDatabases, "AmazonElastiCache": catDatabases,
	"AmazonDocDB": catDatabases, "AmazonNeptune": catDatabases, "AmazonMemoryDB": catDatabases,
	"AmazonTimestream": catDatabases, "AmazonMCS": catDatabases,
	"AmazonRedshift": catAnalytics, "AmazonAthena": catAnalytics, "AWSGlue": catAnalytics,
	"AmazonKinesis": catAnalytics, "AmazonKinesisFirehose": catAnalytics, "AmazonES": catAnalytics,
	"ElasticMapReduce": catAnalytics, "AmazonQuickSight": catAnalytics, "AmazonMSK": catAnalytics,
	"AmazonVPC": catNetworking, "AmazonCloudFront": catNetworking, "AmazonRoute53": catNetworking,
	"AWSDataTransfer": catNetworking, "AWSDirectConnect": catNetworking, "AWSELB": catNetworking,
	"AWSGlobalAccelerator": catNetworking,
	"AmazonCloudWatch":     catManagement, "AWSCloudTrail": catManagement, "AWSConfig": catManagement,
	"AWSSystemsManager": catManagement, "AWSCostExplorer": catManagement,
	"awskms": catSecurity, "AWSSecretsManager": catSecurity, "awswaf": catSecurity, "AmazonGuardDuty": catSecurity,
	"AWSSecurityHub": catSecurity, "AmazonInspectorV2": catSecurity, "AmazonMacie": catSecurity,
	"AWSShield":     catSecurity,
	"AmazonCognito": catIdentity, "AWSDirectoryService": catIdentity,
	"AmazonSNS": catIntegrate, "AWSQueueService": catIntegrate, "AWSEvents": catIntegrate,
	"AmazonStates": catIntegrate, "AmazonMQ": catIntegrate,
	"AmazonSageMaker": catAI, "AmazonBedrock": catAI, "AmazonRekognition": catAI, "AmazonTextract": catAI,
	"comprehend": catAI, "AmazonPolly": catAI, "transcribe": catAI, "translate": catAI,
	"CodeBuild": catDeveloper, "AWSCodePipeline": catDeveloper, "AWSCodeArtifact": catDeveloper,
	"AmazonApiGateway": catWeb, "AWSAmplify": catWeb,
	"AmazonConnect": catBusiness, "AmazonSES": catBusiness, "AmazonWorkSpaces": catBusiness,
}

// gcpServiceCategory classifies GCP service descriptions (FOCUS
// ServiceName), because the GCP FOCUS export has no ServiceCategory.
var gcpServiceCategory = map[string]string{
	"Compute Engine": catCompute, "Kubernetes Engine": catCompute, "Cloud Run": catCompute,
	"Cloud Run Functions": catCompute, "Cloud Functions": catCompute, "App Engine": catCompute,
	"Cloud Storage": catStorage, "Filestore": catStorage, "Backup and DR Service": catStorage,
	"Cloud SQL": catDatabases, "Cloud Spanner": catDatabases, "Cloud Bigtable": catDatabases,
	"Cloud Firestore": catDatabases, "Firestore": catDatabases, "Memorystore for Redis": catDatabases,
	"AlloyDB":  catDatabases,
	"BigQuery": catAnalytics, "Dataflow": catAnalytics, "Cloud Dataproc": catAnalytics, "Looker Studio": catAnalytics,
	"Networking": catNetworking, "Cloud DNS": catNetworking, "Cloud CDN": catNetworking,
	"Cloud Load Balancing": catNetworking,
	"Cloud Logging":        catManagement, "Cloud Monitoring": catManagement, "Stackdriver Logging": catManagement,
	"Stackdriver Monitoring": catManagement,
	"Cloud Pub/Sub":          catIntegrate, "Pub/Sub": catIntegrate, "Cloud Scheduler": catIntegrate, "Workflows": catIntegrate,
	"Vertex AI": catAI, "Cloud Vision API": catAI, "Cloud Natural Language API": catAI, "Cloud Speech API": catAI,
	"Gemini API":        catAI,
	"Artifact Registry": catDeveloper, "Cloud Build": catDeveloper, "Container Registry": catDeveloper,
	"Secret Manager": catSecurity, "Cloud Key Management Service (KMS)": catSecurity, "Cloud Armor": catSecurity,
	"Security Command Center": catSecurity,
	"Identity Platform":       catIdentity,
	"API Gateway":             catWeb, "Apigee": catWeb, "Firebase Hosting": catWeb,
}

// categoryCase builds a CASE expression over column that returns the
// mapped category, or NULL. Keys and values are SQL-quoted literals.
func categoryCase(column string, m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("CASE " + column)
	for _, k := range keys {
		b.WriteString("\n        WHEN " + quoteLiteral(k) + " THEN " + quoteLiteral(m[k]))
	}
	b.WriteString("\n    END")
	return b.String()
}

// AWSServiceCategory returns the FOCUS ServiceCategory of a CUR product
// code, or "" when the product code is not classified.
func AWSServiceCategory(productCode string) string { return awsServiceCategory[productCode] }

// GCPServiceCategory returns the FOCUS ServiceCategory of a GCP service
// name, or "" when the service is not classified.
func GCPServiceCategory(service string) string { return gcpServiceCategory[service] }
