package clusterv1

import "testing"

func TestGeneratedTypesExist(t *testing.T) {
	_ = &ServerSpec{Id: "x"}
	_ = &AuthorizeWakeResponse{Ok: true}
	_ = &CapacitySnapshot{CoresUsable: 1}
	var _ NodeServiceServer
	var _ ControlServiceServer
}

func TestB3aGeneratedTypesExist(t *testing.T) {
	_ = &WatchServersRequest{NodeId: "n"}
	_ = &ReportStateRequest{NodeId: "n", ServerId: "s", State: "running"}
	_ = &ServerSliceEvent{Kind: ServerSliceEvent_PUT}
}

func TestB3cGeneratedTypesExist(t *testing.T) {
	_ = &ReportStatsRequest{NodeId: "n", Samples: []*StatsSample{{ServerId: "s", Tps: 20}}}
}

func TestB2aGeneratedTypesExist(t *testing.T) {
	_ = &FilesListRequest{}
	_ = &ReadFileResponse{Truncated: true}
	_ = &BackupMeta{Id: "b"}
	_ = &RunCommandReq{}
	_ = &BeginInstallResp{Started: true}
}

func TestB2bGeneratedTypesExist(t *testing.T) {
	_ = &WorldChunk{Msg: &WorldChunk_Data{Data: []byte("x")}}
	_ = &UploadChunk{Msg: &UploadChunk_Header{Header: &UploadHeader{ServerId: "s", Path: "p"}}}
	_ = &FileChunk{Data: []byte("x")}
}
