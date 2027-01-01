package actorhost

import (
	"context"
	"errors"
	"fmt"
	"log"
	"reflect"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/dapr/go-sdk/actor"
	"github.com/dapr/go-sdk/actor/api"
	"github.com/dapr/go-sdk/actor/codec"
	"github.com/dapr/go-sdk/actor/config"
	actorerr "github.com/dapr/go-sdk/actor/error"
	"github.com/dapr/go-sdk/actor/state"
	daprclient "github.com/dapr/go-sdk/client"
)

// sessionActorRuntime owns actor factories and active containers for one host
// session. It deliberately bypasses the SDK's process-global ActorRunTime so
// registrations from a previous host can never leak into discovery or dispatch,
// and containers always bind the managed sidecar client directly instead of
// dialing the SDK's default gRPC endpoint.
type sessionActorRuntime struct {
	provider daprClientProvider

	mu         sync.RWMutex
	actorTypes []string
	managers   map[string]*sessionActorManager
}

type sessionActorManager struct {
	factory    actor.FactoryContext
	serializer codec.Codec

	mu       sync.Mutex
	active   map[string]*sessionActorContainer
	creating map[string]*sessionActorCreation
}

type sessionActorCreation struct {
	done      chan struct{}
	container *sessionActorContainer
	err       actorerr.ActorErr
}

type sessionActorContainer struct {
	actor      actor.ServerContext
	serializer codec.Codec
	methods    map[string]*sessionMethodType
}

type sessionMethodType struct {
	method    reflect.Method
	ctxType   reflect.Type
	argsType  []reflect.Type
	replyType reflect.Type
}

func newSessionActorRuntime(provider daprClientProvider) *sessionActorRuntime {
	return &sessionActorRuntime{
		provider: provider,
		managers: make(map[string]*sessionActorManager),
	}
}

func (rt *sessionActorRuntime) register(f actor.FactoryContext, opts ...config.Option) {
	if rt == nil || f == nil {
		return
	}
	impl := f()
	if impl == nil {
		log.Printf("actorhost: skipping nil actor factory result")
		return
	}
	actType := strings.TrimSpace(impl.Type())
	if actType == "" {
		log.Printf("actorhost: skipping actor with empty type")
		return
	}
	conf := config.GetConfigFromOptions(opts...)
	serializer, err := codec.GetActorCodec(conf.SerializerType)
	if err != nil {
		log.Printf("actorhost: actor %s serializer %q unavailable: %v", actType, conf.SerializerType, err)
		return
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if manager, ok := rt.managers[actType]; ok {
		manager.factory = f
		manager.serializer = serializer
		return
	}
	rt.actorTypes = append(rt.actorTypes, actType)
	rt.managers[actType] = &sessionActorManager{
		factory:    f,
		serializer: serializer,
		active:     make(map[string]*sessionActorContainer),
		creating:   make(map[string]*sessionActorCreation),
	}
}

func (rt *sessionActorRuntime) registeredTypes() []string {
	if rt == nil {
		return []string{}
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	types := make([]string, len(rt.actorTypes))
	copy(types, rt.actorTypes)
	return types
}

func (rt *sessionActorRuntime) manager(actorType string) *sessionActorManager {
	if rt == nil {
		return nil
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.managers[actorType]
}

func (rt *sessionActorRuntime) invokeActorMethod(
	ctx context.Context,
	actorType, actorID, methodName string,
	payload []byte,
) ([]byte, actorerr.ActorErr) {
	if ctx == nil {
		ctx = context.Background()
	}
	manager := rt.manager(actorType)
	if manager == nil {
		return nil, actorerr.ErrActorTypeNotFound
	}
	container, aerr := manager.getOrCreate(ctx, rt.provider, actorID)
	if aerr != actorerr.Success {
		return nil, aerr
	}
	values, aerr := container.invoke(ctx, methodName, payload)
	if aerr != actorerr.Success {
		return nil, aerr
	}
	if len(values) == 1 {
		if !values[0].IsNil() {
			return nil, actorerr.ErrActorInvokeFailed
		}
		return nil, actorerr.Success
	}
	if len(values) != 2 {
		return nil, actorerr.ErrActorMethodNoFound
	}
	if !values[1].IsNil() {
		return nil, actorerr.ErrActorInvokeFailed
	}
	data, err := container.serializer.Marshal(values[0].Interface())
	if err != nil {
		return nil, actorerr.ErrActorMethodSerializeFailed
	}
	if err := container.actor.SaveState(ctx); err != nil {
		return nil, actorerr.ErrSaveStateFailed
	}
	return data, actorerr.Success
}

func (rt *sessionActorRuntime) invokeReminder(
	ctx context.Context,
	actorType, actorID, reminderName string,
	payload []byte,
) actorerr.ActorErr {
	if ctx == nil {
		ctx = context.Background()
	}
	manager := rt.manager(actorType)
	if manager == nil {
		return actorerr.ErrActorTypeNotFound
	}
	container, aerr := manager.getOrCreate(ctx, rt.provider, actorID)
	if aerr != actorerr.Success {
		return aerr
	}
	callee, ok := container.actor.(actor.ReminderCallee)
	if !ok {
		return actorerr.ErrReminderFuncUndefined
	}
	params := &api.ActorReminderParams{}
	if err := container.serializer.Unmarshal(payload, params); err != nil {
		log.Printf("actorhost: failed to unmarshal reminder param: %v", err)
		return actorerr.ErrRemindersParamsInvalid
	}
	callee.ReminderCall(reminderName, params.Data, params.DueTime, params.Period)
	return actorerr.Success
}

func (rt *sessionActorRuntime) invokeTimer(
	ctx context.Context,
	actorType, actorID, timerName string,
	payload []byte,
) actorerr.ActorErr {
	if ctx == nil {
		ctx = context.Background()
	}
	manager := rt.manager(actorType)
	if manager == nil {
		return actorerr.ErrActorTypeNotFound
	}
	container, aerr := manager.getOrCreate(ctx, rt.provider, actorID)
	if aerr != actorerr.Success {
		return aerr
	}
	params := &api.ActorTimerParam{}
	if err := container.serializer.Unmarshal(payload, params); err != nil {
		log.Printf("actorhost: failed to unmarshal timer param: %v", err)
		return actorerr.ErrTimerParamsInvalid
	}
	_, aerr = container.invoke(ctx, params.CallBack, params.Data)
	return aerr
}

func (rt *sessionActorRuntime) deactivate(actorType, actorID string) actorerr.ActorErr {
	manager := rt.manager(actorType)
	if manager == nil {
		return actorerr.ErrActorTypeNotFound
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if _, ok := manager.active[actorID]; !ok {
		return actorerr.ErrActorIDNotFound
	}
	delete(manager.active, actorID)
	return actorerr.Success
}

func (m *sessionActorManager) getOrCreate(
	ctx context.Context,
	provider daprClientProvider,
	actorID string,
) (*sessionActorContainer, actorerr.ActorErr) {
	m.mu.Lock()
	if container, ok := m.active[actorID]; ok {
		m.mu.Unlock()
		return container, actorerr.Success
	}
	if creation, ok := m.creating[actorID]; ok {
		m.mu.Unlock()
		<-creation.done
		return creation.container, creation.err
	}
	if m.factory == nil {
		m.mu.Unlock()
		return nil, actorerr.ErrActorFactoryNotSet
	}
	creation := &sessionActorCreation{done: make(chan struct{})}
	m.creating[actorID] = creation
	factory := m.factory
	serializer := m.serializer
	m.mu.Unlock()

	container, aerr := createSessionActorContainer(ctx, provider, actorID, factory, serializer)

	m.mu.Lock()
	delete(m.creating, actorID)
	if aerr == actorerr.Success {
		m.active[actorID] = container
	}
	creation.container = container
	creation.err = aerr
	close(creation.done)
	m.mu.Unlock()
	return container, aerr
}

func createSessionActorContainer(
	ctx context.Context,
	provider daprClientProvider,
	actorID string,
	factory actor.FactoryContext,
	serializer codec.Codec,
) (*sessionActorContainer, actorerr.ActorErr) {
	impl := factory()
	if impl == nil {
		return nil, actorerr.ErrActorServerInvalid
	}
	impl.SetID(actorID)
	var client daprclient.Client
	if provider != nil {
		client = provider.Client()
	}
	if client == nil {
		return nil, actorerr.ErrSaveStateFailed
	}
	impl.SetStateManager(state.NewActorStateManagerContext(
		impl.Type(),
		actorID,
		state.NewDaprStateAsyncProvider(client),
	))
	if err := impl.SaveState(ctx); err != nil {
		return nil, actorerr.ErrSaveStateFailed
	}
	methods, err := buildSessionMethodMap(impl)
	if err != nil {
		log.Printf("actorhost: failed to inspect actor %s methods: %v", impl.Type(), err)
		return nil, actorerr.ErrActorServerInvalid
	}
	container := &sessionActorContainer{
		actor:      impl,
		serializer: serializer,
		methods:    methods,
	}
	return container, actorerr.Success
}

func (c *sessionActorContainer) invoke(
	ctx context.Context,
	methodName string,
	param []byte,
) ([]reflect.Value, actorerr.ActorErr) {
	methodType, ok := c.methods[methodName]
	if !ok {
		return nil, actorerr.ErrActorMethodNoFound
	}
	if len(methodType.argsType) > 1 {
		return nil, actorerr.ErrActorMethodSerializeFailed
	}
	args := make([]reflect.Value, 0, 3)
	args = append(args, reflect.ValueOf(c.actor))
	if methodType.ctxType != nil {
		args = append(args, reflect.ValueOf(ctx))
	}
	if len(methodType.argsType) == 1 {
		paramValue := reflect.New(methodType.argsType[0])
		if err := c.serializer.Unmarshal(param, paramValue.Interface()); err != nil {
			return nil, actorerr.ErrActorMethodSerializeFailed
		}
		args = append(args, paramValue.Elem())
	}
	return methodType.method.Func.Call(args), actorerr.Success
}

var sessionIgnoredActorMethods = buildSessionIgnoredActorMethods()

func buildSessionIgnoredActorMethods() map[string]struct{} {
	ignored := map[string]struct{}{"Type": {}}
	baseType := reflect.TypeOf(&actor.ServerImplBaseCtx{})
	for i := 0; i < baseType.NumMethod(); i++ {
		ignored[baseType.Method(i).Name] = struct{}{}
	}
	reminderType := reflect.TypeOf((*actor.ReminderCallee)(nil)).Elem()
	for i := 0; i < reminderType.NumMethod(); i++ {
		ignored[reminderType.Method(i).Name] = struct{}{}
	}
	return ignored
}

func buildSessionMethodMap(rcvr actor.ServerContext) (map[string]*sessionMethodType, error) {
	typ := reflect.TypeOf(rcvr)
	if typ == nil {
		return nil, errors.New("actorhost: nil actor implementation")
	}
	if typ.Kind() != reflect.Pointer {
		return nil, fmt.Errorf("actorhost: actor implementation %s must be a pointer", typ)
	}
	elem := typ.Elem()
	if elem.Name() != "" && !isExportedActorTypeName(elem.Name()) {
		return nil, fmt.Errorf("actorhost: type %s is not exported", elem.Name())
	}
	methods := make(map[string]*sessionMethodType)
	for i := 0; i < typ.NumMethod(); i++ {
		method := typ.Method(i)
		if _, skip := sessionIgnoredActorMethods[method.Name]; skip {
			continue
		}
		methodType, err := suitableSessionMethod(method)
		if err != nil {
			log.Printf("actorhost: method %s is illegal, err = %s, just skip it", method.Name, err)
			continue
		}
		methods[method.Name] = methodType
	}
	return methods, nil
}

func suitableSessionMethod(method reflect.Method) (*sessionMethodType, error) {
	mtype := method.Type
	inNum := mtype.NumIn()
	outNum := mtype.NumOut()
	if outNum > 2 || outNum == 0 {
		return nil, errors.New("the method must have one or two return values")
	}
	if returnType := mtype.Out(outNum - 1); returnType != typeOfError {
		return nil, fmt.Errorf("the latest return type %s of method %q is not error", returnType, method.Name)
	}
	var replyType reflect.Type
	if outNum == 2 {
		replyType = mtype.Out(0)
		if !isExportedOrBuiltinActorType(replyType) {
			return nil, fmt.Errorf("reply type of method %s not exported{%v}", method.Name, replyType)
		}
	}
	var ctxType reflect.Type
	index := 1
	if inNum > 1 && mtype.In(1).String() == "context.Context" {
		ctxType = mtype.In(1)
		index = 2
	}
	argsType := make([]reflect.Type, 0, inNum)
	for ; index < inNum; index++ {
		argsType = append(argsType, mtype.In(index))
		if !isExportedOrBuiltinActorType(mtype.In(index)) {
			return nil, fmt.Errorf("argument type of method %q not exported %v", method.Name, mtype.In(index))
		}
	}
	return &sessionMethodType{
		method:    method,
		ctxType:   ctxType,
		argsType:  argsType,
		replyType: replyType,
	}, nil
}

func isExportedActorTypeName(name string) bool {
	r, _ := utf8.DecodeRuneInString(name)
	return unicode.IsUpper(r)
}

func isExportedOrBuiltinActorType(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return isExportedActorTypeName(t.Name()) || t.PkgPath() == ""
}

var typeOfError = reflect.TypeOf((*error)(nil)).Elem()
