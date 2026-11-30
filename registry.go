package main

import (
 "context"
 "encoding/json"
 "errors"
 "fmt"
 "sync"
 "bytes"
 "time"

 "github.com/modelcontextprotocol/go-sdk/mcp"
)

type ToolResponse[T any] struct {
 ToolCallID string `json:"tool_call_id,omitempty"`
 Result T `json:"result"`
 Error string `json:"error,omitempty"`
 ErrorDetails *GitHubAPIError `json:"error_details,omitempty"`
}
type toolFunc[I,O any] func(context.Context,Config,I)(O,error)
func registerNative[I,O any](server *mcp.Server,start Config,path string,slots chan struct{},calls *callLogger,name,description string,fn toolFunc[I,O]){
 if !start.enabled(name){return}
 coordinators:=make(chan struct{},cap(slots))
 tool:=&mcp.Tool{Name:name,Description:description}
 if name=="github_project_sync"||name=="github_project_create_tasks"{tool.InputSchema=githubSyncInputSchema()}
 mcp.AddTool(server,tool,func(ctx context.Context,_ *mcp.CallToolRequest,in I)(result *mcp.CallToolResult,out ToolResponse[O],err error){
  callID:=newToolCallID();finish:=calls.beginWithID(name,in,callID);defer func(){out.ToolCallID=callID;finish(err==nil&&out.Error=="","",out)}()
  if err:=ctx.Err();err!=nil{return nil,out,err}
  if name!="batch"{select{case slots<-struct{}{}:defer func(){<-slots}();default:out.Error="tool concurrency limit reached";return &mcp.CallToolResult{},out,nil}}else{select{case coordinators<-struct{}{}:defer func(){<-coordinators}();default:out.Error="batch concurrency limit reached";return &mcp.CallToolResult{},out,nil};ctx=context.WithValue(ctx,batchSlotsKey{},slots);ctx=context.WithValue(ctx,batchLoggerKey{},calls)}
  c,e:=loadConfig(path);if e!=nil{out.Error="invalid configuration";return &mcp.CallToolResult{},out,nil}
  // Registration is fixed until restart; enforce startup allowlist in batches.
  c.Tools=start.Tools
  ctx,cancel:=context.WithTimeout(ctx,time.Duration(c.TimeoutSeconds)*time.Second);defer cancel()
  out.Result,e=fn(ctx,c,in);if e!=nil{out.Error=e.Error();if isGitHubWBSTool(name)||isGitHubSyncTool(name)||isGitHubWorkflowTool(name)||isGitHubAdminTool(name)||isGitHubClassificationTool(name){out.ErrorDetails=githubErrorDetails(e,name);out.Error=out.ErrorDetails.Message}}
  return &mcp.CallToolResult{},out,nil
 })
}
func registerNativeTools(server *mcp.Server,c Config,path string,slots chan struct{},calls *callLogger){
 notifier:=newNotifier(calls)
 registerNative(server,c,path,slots,calls,"github_label_manage","List/get and create/edit/delete repository label definitions; no issue assignment.",githubLabelManage)
 registerNative(server,c,path,slots,calls,"github_milestone_manage","List/get and create/edit/close/reopen/delete repository milestone definitions; no issue assignment.",githubMilestoneManage)
 registerNative(server,c,path,slots,calls,"github_issue_type_manage","Create/edit/enable/disable/delete organization issue type definitions; list via github_issue_types.",githubIssueTypeManage)
 registerNative(server,c,path,slots,calls,"github_project_create","Create an organization Projects V2 project, optionally link an authorized repository; guards ambiguous creation retries.",githubProjectCreate)
 registerNative(server,c,path,slots,calls,"github_project_copy","Copy authorized project configuration with optional same-organization drafts; guards duplicate creation.",githubProjectCopy)
 registerNative(server,c,path,slots,calls,"github_project_create_field","Create a supported custom field with select options or iteration configuration.",githubProjectCreateField)
 registerNative(server,c,path,slots,calls,"github_project_edit_field","Rename a custom field or replace select options preserving stable option IDs.",githubProjectEditField)
 registerNative(server,c,path,slots,calls,"github_project_delete_field","Delete an authorized custom field; requires destructive authorization and confirmation.",githubProjectDeleteField)
 registerNative(server,c,path,slots,calls,"github_project_convert_draft","Convert a draft project item into an issue in an explicitly authorized repository.",githubProjectConvertDraft)
 registerNative(server,c,path,slots,calls,"github_project_views","List project views and supported visible-field configuration with cursor pagination.",githubProjectViews)
 registerNative(server,c,path,slots,calls,"github_project_manage_view","Create, edit or delete a view using documented GitHub view configuration fields.",githubProjectManageView)
 registerNative(server,c,path,slots,calls,"github_project_status_update","Publish or list project status updates; guards ambiguous publication retries.",githubProjectStatusUpdate)
 registerNative(server,c,path,slots,calls,"github_project_manage_repository","Link, unlink or list explicitly authorized project repositories.",githubProjectManageRepository)
 registerNative(server,c,path,slots,calls,"github_project_manage_iteration","Replace iteration configuration preserving existing IDs; destructive removal requires confirmation.",githubProjectManageIteration)
 registerNative(server,c,path,slots,calls,"github_project_summary","Calculate bounded issue-only project progress, blockers, parent and planning group statistics with completeness evidence.",githubProjectWorkflowSummary)
 registerNative(server,c,path,slots,calls,"github_project_next_tasks","Select dependency-qualified ready leaf tasks using configured project workflow, priority and assignment filters; refuse incomplete scans.",githubProjectNextTasks)
 registerNative(server,c,path,slots,calls,"github_project_transition","Validate a configured project workflow transition against expected status, dependency and completion evidence; supports dry run.",githubProjectTransition)
 registerNative(server,c,path,slots,calls,"github_project_reconcile","Preview or explicitly reconcile completed issues to configured Done status, children before parents, with complete evidence and bounded per-item outcomes.",githubProjectReconcile)
 registerNative(server,c,path,slots,calls,"github_project_batch_update","Execute an explicit dependency-ordered batch of project item attachments, field updates, archive/restore/remove operations. Supports dry run and structured partial results.",githubProjectBatchUpdate)
 registerNative(server,c,path,slots,calls,"github_project_sync","Reconcile a bounded roadmap with repository issues, project membership, hierarchy, dependencies and custom fields. Stable external IDs and dry-run supported.",githubProjectSync)
 registerNative(server,c,path,slots,calls,"github_project_create_tasks","Create missing repository-backed tasks with project membership, hierarchy, dependencies and custom fields; preserve existing issue properties.",githubProjectCreateTasks)
 registerNative(server,c,path,slots,calls,"github_issue_subissues","Inspect bounded recursive WBS, parent and leaf completion counts. Does not duplicate flat issue reads.",githubIssueSubissues)
 registerNative(server,c,path,slots,calls,"github_issue_manage_subissue","Add, remove or reorder an authorized sub-issue; reconcile mutation results.",githubIssueManageSubissue)
 registerNative(server,c,path,slots,calls,"github_issue_dependencies","Inspect both dependency directions and unresolved blockers on a page; incomplete pages cannot establish readiness.",githubIssueDependencies)
 registerNative(server,c,path,slots,calls,"github_issue_manage_dependency","Add or remove a native dependency with cycle detection and state reconciliation.",githubIssueManageDependency)
 registerNative(server,c,path,slots,calls,"github_issue_types","List available organization issue types.",githubIssueTypes)
 registerNative(server,c,path,slots,calls,"github_issue_set_type","Set or clear an issue type by name; verify actual resulting type.",githubIssueSetType)
 registerNative(server,c,path,slots,calls,"github_project_list","List accessible Projects v2 in an allowed GitHub organization. Supports cursor pagination.",githubProjectList)
 registerNative(server,c,path,slots,calls,"github_project_get","Get an organization project by its project number.",githubProjectGet)
 registerNative(server,c,path,slots,calls,"github_project_fields","List project fields, IDs, select options and iterations with pagination.",githubProjectFields)
 registerNative(server,c,path,slots,calls,"github_project_items","List project items, linked issues or pull requests, and initial field values with pagination.",githubProjectItems)
 registerNative(server,c,path,slots,calls,"github_project_item_get","Get an item and its paginated custom field values in a selected project.",githubProjectItemGet)
 registerNative(server,c,path,slots,calls,"github_project_add_item","Add an existing GitHub issue or pull request to a project by URL or node ID.",githubProjectAddItem)
 registerNative(server,c,path,slots,calls,"github_project_create_draft","Create a draft issue in a project.",githubProjectCreateDraft)
 registerNative(server,c,path,slots,calls,"github_project_update_field","Set or clear one project item field: text, number, date, single-select or iteration.",githubProjectUpdateField)
 registerNative(server,c,path,slots,calls,"github_project_manage_item","Archive, restore, remove or move a project item. Remove does not delete the underlying issue or pull request.",githubProjectManageItem)
 registerNative(server,c,path,slots,calls,"github_project_update","Update project title, short description, README or open/closed state.",githubProjectUpdate)
 registerNative(server,c,path,slots,calls,"notify","Submit a macOS dialog or system notification on the local desktop. Returns immediately; submitted does not confirm display or acknowledgement.",notifier.submit)
 registerNative(server,c,path,slots,calls,"file_read","Read an explicit inclusive line range of a UTF-8 file; returns content and SHA-256.",fileRead)
 registerNative(server,c,path,slots,calls,"file_write","Create a UTF-8 file, or explicitly overwrite it. Supports conditional SHA-256.",fileWrite)
 registerNative(server,c,path,slots,calls,"file_edit","Replace an exact unique string or inclusive line range; optional expected SHA-256.",fileEdit)
 registerNative(server,c,path,slots,calls,"file_info","Get metadata for multiple paths.",fileInfo)
 registerNative(server,c,path,slots,calls,"file_search","Search one UTF-8 file using a Go regular expression.",fileSearch)
 registerNative(server,c,path,slots,calls,"file_grep","Search files recursively using a Go regular expression and optional glob filters.",fileGrep)
 registerNative(server,c,path,slots,calls,"file_glob","Find paths matching a glob pattern, including **.",fileGlob)
 registerNative(server,c,path,slots,calls,"directory_list","List directory entries with bounded recursion.",directoryList)
 registerNative(server,c,path,slots,calls,"batch","Run independent read-only native tool operations with bounded parallelism and output.",batch)
}
type BatchOperation struct{ID string `json:"id"`;Tool string `json:"tool"`;Arguments map[string]any `json:"arguments"`}
type BatchInput struct{Operations []BatchOperation `json:"operations"`;Parallel bool `json:"parallel,omitempty"`}
type BatchResult struct{ID string `json:"id"`;Result any `json:"result,omitempty"`;Error string `json:"error,omitempty"`}
type BatchOutput struct{Results []BatchResult `json:"results"`;Truncated bool `json:"truncated"`}
func dispatch[I,O any](ctx context.Context,c Config,args map[string]any,fn toolFunc[I,O])(any,error){
 b,e:=json.Marshal(args);if e!=nil{return nil,e};var in I
 d:=json.NewDecoder(bytes.NewReader(b));d.DisallowUnknownFields();if e=d.Decode(&in);e!=nil{return nil,e};return fn(ctx,c,in)
}
func readOperation(ctx context.Context,c Config,op BatchOperation)(any,error){
 if !c.enabled(op.Tool){return nil,errors.New("tool not enabled")}
 switch op.Tool{
 case "file_read":return dispatch(ctx,c,op.Arguments,fileRead)
 case "file_info":return dispatch(ctx,c,op.Arguments,fileInfo)
 case "file_search":return dispatch(ctx,c,op.Arguments,fileSearch)
 case "file_grep":return dispatch(ctx,c,op.Arguments,fileGrep)
 case "file_glob":return dispatch(ctx,c,op.Arguments,fileGlob)
 case "directory_list":return dispatch(ctx,c,op.Arguments,directoryList)
 default:return nil,errors.New("batch permits read-only operations only")
 }
}
type batchSlotsKey struct{}
type batchLoggerKey struct{}
func batch(ctx context.Context,c Config,in BatchInput)(BatchOutput,error){
 out:=BatchOutput{Results:[]BatchResult{}}
 if len(in.Operations)==0||len(in.Operations)>c.Batch.MaxOperations{return out,errors.New("invalid batch size")}
 ids:=map[string]bool{}
 for _,op:=range in.Operations{if op.ID==""||len(op.ID)>128||ids[op.ID]{return out,errors.New("batch IDs must be nonempty and unique")};ids[op.ID]=true}
 slots,_:=ctx.Value(batchSlotsKey{}).(chan struct{})
 if slots==nil{slots=make(chan struct{},maxInt(1,c.Batch.MaxParallel))}
 workers:=1;if in.Parallel{workers=min(c.Batch.MaxParallel,len(in.Operations),cap(slots))}
 // Process one bounded window at a time. Each operation holds a shared slot;
 // the coordinator itself never holds one, avoiding nested semaphore deadlocks.
 used:=64
 for base:=0;base<len(in.Operations);base+=workers{
  if e:=ctx.Err();e!=nil{return out,e}
  end:=min(base+workers,len(in.Operations))
  results:=make([]json.RawMessage,end-base)
  var wg sync.WaitGroup
  for i:=base;i<end;i++{wg.Add(1);go func(i int){defer wg.Done()
   op:=in.Operations[i]
   r:=BatchResult{ID:op.ID}
   if logger,ok:=ctx.Value(batchLoggerKey{}).(*callLogger);ok{finish:=logger.begin(op.Tool,op.Arguments);defer func(){finish(r.Error=="", " batch_id="+fmt.Sprintf("%q",op.ID),r)}()}
   select{case slots<-struct{}{}:
    defer func(){<-slots}()
    limited:=c
    limited.Filesystem.MaxReadBytes=min(c.Filesystem.MaxReadBytes,c.Batch.MaxOutputBytes)
    limited.Filesystem.MaxSearchResults=min(c.Filesystem.MaxSearchResults,maxInt(1,c.Batch.MaxOutputBytes/256))
    v,e:=readOperation(ctx,limited,op);r.Result=v;if e!=nil{r.Error=e.Error()}
   case <-ctx.Done():r.Error=ctx.Err().Error()
   }
   b,e:=json.Marshal(r)
   if e!=nil||len(b)>c.Batch.MaxOutputBytes{r.Error="operation output exceeds batch budget";b,_=json.Marshal(BatchResult{ID:op.ID,Error:r.Error})}
   results[i-base]=b
  }(i)}
  wg.Wait()
  for _,b:=range results{
   if used+len(b)+1>c.Batch.MaxOutputBytes{out.Truncated=true;return out,nil}
   var r BatchResult
   if e:=json.Unmarshal(b,&r);e!=nil{return out,fmt.Errorf("decode batch result: %w",e)}
   used+=len(b)+1;out.Results=append(out.Results,r)
  }
 }
 return out,nil
}
