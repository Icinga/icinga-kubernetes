package sync

import (
	"github.com/icinga/icinga-go-library/logging"
	"github.com/icinga/icinga-kubernetes/internal/schema"
	"github.com/pkg/errors"
	"go.uber.org/zap"
	kmetav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
)

type EventHandler struct {
	queue workqueue.TypedInterface[KChange]
	log   *logging.Logger
}

func NewEventHandler(queue workqueue.TypedInterface[KChange], log *logging.Logger) cache.ResourceEventHandler {
	return &EventHandler{queue: queue, log: log}
}

func (e *EventHandler) OnAdd(obj any, _ bool) {
	if err := e.enqueue(KChangeUpsert, obj, cache.MetaNamespaceKeyFunc); err != nil {
		e.log.Errorw("Cannot enqueue change", zap.String("type", string(KChangeUpsert)), logging.Error(err))
	}
}

func (e *EventHandler) OnUpdate(_, newObj any) {
	if err := e.enqueue(KChangeUpsert, newObj, cache.MetaNamespaceKeyFunc); err != nil {
		e.log.Errorw("Cannot enqueue change", zap.String("type", string(KChangeUpsert)), logging.Error(err))
	}
}

func (e *EventHandler) OnDelete(obj any) {
	if err := e.enqueue(KChangeDelete, obj, cache.DeletionHandlingMetaNamespaceKeyFunc); err != nil {
		e.log.Errorw("Cannot enqueue change", zap.String("type", string(KChangeDelete)), logging.Error(err))
	}
}

// enqueue takes an object and creates a KChange out of it which is then added
// to the queue. It generates a key for the object with the given keyFunc.
func (e *EventHandler) enqueue(changeType KChangeType, obj any, keyFunc cache.KeyFunc) error {
	var kobj kmetav1.Object

	switch t := obj.(type) {
	case kmetav1.Object:
		kobj = t
	case cache.DeletedFinalStateUnknown:
		var ok bool
		kobj, ok = t.Obj.(kmetav1.Object)
		if !ok {
			return errors.Errorf("%T is not of type kmetav1.Object", t.Obj)
		}
	default:
		return errors.Errorf("unknown object type %T", obj)
	}

	kkey, err := keyFunc(obj)
	if err != nil {
		return errors.Wrapf(err, "cannot make key for object of type %T", obj)
	}

	change := NewKChange(changeType, schema.EnsureUUID(kobj.GetUID()), kkey)

	e.queue.Add(change)

	e.log.Debugw("Added change to queue", zap.Inline(change))

	return nil
}
