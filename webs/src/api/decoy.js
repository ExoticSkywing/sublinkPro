import request from './request';

const root = '/v1/decoy';

export function getDecoyRules() {
  return request({
    url: `${root}/rules`,
    method: 'get'
  });
}

export function createDecoyRule(data) {
  return request({
    url: `${root}/rules`,
    method: 'post',
    data
  });
}

export function updateDecoyRule(id, data) {
  return request({
    url: `${root}/rules/${id}`,
    method: 'put',
    data
  });
}

export function deleteDecoyRule(id) {
  return request({
    url: `${root}/rules/${id}`,
    method: 'delete'
  });
}

export function getDecoyOptions() {
  return request({
    url: `${root}/options`,
    method: 'get'
  });
}

export function quickAssignDecoy(data) {
  return request({
    url: `${root}/quick-assign`,
    method: 'post',
    data
  });
}

export function quickRemoveDecoy(data) {
  return request({
    url: `${root}/quick-remove`,
    method: 'post',
    data
  });
}

export function quickExcludeDecoyIP(data) {
  return request({
    url: `${root}/quick-exclude`,
    method: 'post',
    data
  });
}

export function quickUnexcludeDecoyIP(data) {
  return request({
    url: `${root}/quick-unexclude`,
    method: 'post',
    data
  });
}

export const decoyAPI = {
  getRules: getDecoyRules,
  createRule: createDecoyRule,
  updateRule: updateDecoyRule,
  deleteRule: deleteDecoyRule,
  getOptions: getDecoyOptions,
  quickAssign: quickAssignDecoy,
  quickRemove: quickRemoveDecoy,
  quickExclude: quickExcludeDecoyIP,
  quickUnexclude: quickUnexcludeDecoyIP
};
